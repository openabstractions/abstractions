package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"strings"
	"testing"
	"time"

	casapi "github.com/openabstractions/abstraction-cas/go/api"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	"github.com/openabstractions/abstraction-identity/remote"
	inference "github.com/openabstractions/abstraction-inference/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	sapi "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	digestfmt "github.com/openabstractions/abstraction-storage/go/digest"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
)

// A paired key writes chat text through the remote listener into its own
// records: Missing tells it nothing about text a local program stored, an
// upload cut by a lost connection resumes where it stopped, the text is
// readable only as the key's own, and text no chat ever names leaves with the
// store's sweep.
func TestPairedKeyStoresOnlyItsOwnChatText(t *testing.T) {
	rights, services, config, peer := incomingFixture(t)
	mapped, err := remote.SubjectOf(peer, config.Admit)
	if err != nil {
		t.Fatal(err)
	}
	paired := inference.Subject{Account: rights.owner, Program: mapped.Program()}
	if err := rights.policy.Set(rwire.Subject{Account: paired.Account, Program: paired.Program}, remoteServeAction, "account", true); err != nil {
		t.Fatal(err)
	}
	content := pairedContent(t, rights)
	store := content.text
	now := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return now }
	services.content = content
	prepared, err := fixturePrepareRemote(context.Background(), fixtureRemoteOptions(config), rights, services)
	if err != nil {
		t.Fatal(err)
	}
	transport := remoteFixtureTransport(func(frame []byte) ([]byte, error) {
		return prepared.server.Handler(context.Background(), peer, frame)
	})
	reader := sapi.NewContentReaderClient(transport)
	writer := sapi.NewContentWriterClient(transport)

	text, digest := chatText(3<<16 + 100)
	local := inference.Subject{Account: rights.owner, Program: `C:\Apps\local.exe`}
	if err := store.put(context.Background(), local, digest, bytes.NewReader(text)); err != nil {
		t.Fatal(err)
	}
	missing, err := reader.Missing([]string{digest})
	if err != nil || missing.Outcome != sapi.MissingOutcomeAnswered || len(missing.Missing) != 1 {
		t.Fatalf("a local program's text must read as missing to a paired key: %+v %v", missing, err)
	}

	const request = "relay-upload-0001"
	begun, err := writer.Begin(request, digest, int64(len(text)))
	if err != nil || begun.Outcome != sapi.BeginOutcomeStarted {
		t.Fatalf("begin: %+v %v", begun, err)
	}
	if a, err := writer.Append(begun.Upload.Handle, 0, text[:1<<16]); err != nil || a.Outcome != sapi.AppendOutcomeAccepted {
		t.Fatalf("append: %+v %v", a, err)
	}
	// The connection drops; the relay asks again and resumes.
	again, err := writer.Begin(request, digest, int64(len(text)))
	if err != nil || again.Outcome != sapi.BeginOutcomeStarted || again.Upload.Received != 1<<16 {
		t.Fatalf("resume: %+v %v", again, err)
	}
	for offset := again.Upload.Received; offset < int64(len(text)); {
		end := min(offset+1<<16, int64(len(text)))
		a, err := writer.Append(again.Upload.Handle, offset, text[offset:end])
		if err != nil || a.Outcome != sapi.AppendOutcomeAccepted {
			t.Fatalf("append at %d: %+v %v", offset, a, err)
		}
		offset = a.Received
	}
	if c, err := writer.Commit(again.Upload.Handle); err != nil || c.Outcome != sapi.CommitOutcomeCommitted {
		t.Fatalf("commit: %+v %v", c, err)
	}
	if missing, err := reader.Missing([]string{digest}); err != nil || len(missing.Missing) != 0 {
		t.Fatalf("after commit: %+v %v", missing, err)
	}
	if got, outcome := readText(t, store, paired, digest); outcome != inference.ContentResolved || !bytes.Equal(got, text) {
		t.Fatalf("the paired key's text: %v, %d bytes", outcome, len(got))
	}
	if left := store.missing(inference.Subject{Account: rights.owner, Program: `C:\Apps\other.exe`}, []string{digest}); len(left) != 1 {
		t.Fatal("another program reads the paired key's text")
	}

	// The key uploaded and never started a chat: the sweep removes it.
	now = now.Add(time.Hour)
	store.sweep()
	if left := store.missing(paired, []string{digest}); len(left) != 1 {
		t.Fatal("text no chat named outlived the sweep")
	}
}

// A paired key's picture becomes its own request input when this runtime's
// rights let the key send pictures, and a refusal reads as forbidden.
func TestPairedKeyPictureFollowsTheReceivingRights(t *testing.T) {
	rights, services, config, peer := incomingFixture(t)
	mapped, err := remote.SubjectOf(peer, config.Admit)
	if err != nil {
		t.Fatal(err)
	}
	paired := rwire.Subject{Account: rights.owner, Program: mapped.Program()}
	if err := rights.policy.Set(paired, remoteServeAction, "account", true); err != nil {
		t.Fatal(err)
	}
	content := pairedContent(t, rights)
	services.content = content
	prepared, err := fixturePrepareRemote(context.Background(), fixtureRemoteOptions(config), rights, services)
	if err != nil {
		t.Fatal(err)
	}
	transport := remoteFixtureTransport(func(frame []byte) ([]byte, error) {
		return prepared.server.Handler(context.Background(), peer, frame)
	})
	reader := sapi.NewContentReaderClient(transport)
	writer := sapi.NewContentWriterClient(transport)
	picture := append([]byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR"), bytes.Repeat([]byte{0x80, 0x01}, 100<<10)...)
	digest := digestOfBytes(picture)
	upload := func(request string) sapi.CommitOutcome {
		begun, err := writer.Begin(request, digest, int64(len(picture)))
		if err != nil || begun.Outcome != sapi.BeginOutcomeStarted {
			t.Fatalf("begin: %+v %v", begun, err)
		}
		for offset := int64(0); offset < int64(len(picture)); {
			end := min(offset+1<<16, int64(len(picture)))
			a, err := writer.Append(begun.Upload.Handle, offset, picture[offset:end])
			if err != nil || a.Outcome != sapi.AppendOutcomeAccepted {
				t.Fatalf("append: %+v %v", a, err)
			}
			offset = a.Received
		}
		c, err := writer.Commit(begun.Upload.Handle)
		if err != nil {
			t.Fatal(err)
		}
		return c.Outcome
	}
	if got := upload("relay-picture-0001"); got != sapi.CommitOutcomeForbidden {
		t.Fatalf("a key without the picture right: %s", got)
	}
	for _, action := range []string{contentReadAction, contentWriteAction} {
		if err := rights.policy.Set(paired, action, inference.InputResource(inference.InputImage), true); err != nil {
			t.Fatal(err)
		}
	}
	if got := upload("relay-picture-0002"); got != sapi.CommitOutcomeCommitted {
		t.Fatalf("a key with the picture right: %s", got)
	}
	if missing, err := reader.Missing([]string{digest}); err != nil || len(missing.Missing) != 0 {
		t.Fatalf("the key's own picture: %+v %v", missing, err)
	}
	if err := content.authorizeRead(context.Background(), rwire.Subject{Account: rights.owner, Program: `C:\Apps\other.exe`}, digest, inference.InputImage); err == nil {
		t.Fatal("another program reads the key's picture")
	}
}

// pairedContent composes the runtime's content store with the text store and
// the one storage writer the paired listener serves a key through.
func pairedContent(t *testing.T, rights *runtimeRights) *runtimeContent {
	t.Helper()
	for _, action := range []string{contentReadAction, contentWriteAction} {
		if err := rights.policy.RegisterAction(action); err != nil {
			t.Fatal(err)
		}
	}
	state := t.TempDir()
	runtimeOptions, _ := isolatedRuntime(t)
	content, err := composeContent(runtimeOptions, state, rights)
	if err != nil {
		t.Fatal(err)
	}
	if err := content.enableText(textStoreDir(state), &fakeTextKeys{}); err != nil {
		t.Fatal(err)
	}
	var options host.Options
	content.configure(&options)
	component, err := storageservice.NewComponent(options.Storage, options.StoragePolicy)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { component.Close() })
	steps := []error{
		component.EnableWriter(options.StorageWritePolicy, options.StorageWriteLimit, casapi.FileStore{}, options.StorageWriteRecordPath),
		component.EnableStaging(options.StorageStaging),
		component.EnableRoom(options.StorageRoom),
		component.EnableSources(options.StorageSources, options.StoragePresent),
		component.EnableCallers(*options.StorageCallers),
	}
	for _, err := range steps {
		if err != nil {
			t.Fatal(err)
		}
	}
	servicesFor := component.ServicesFor
	content.storageFor.Store(&servicesFor)
	return content
}

func digestOfBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return digestfmt.Hex(sum[:])
}

// A paired key's stored text is held and sized for the chat that names it.
func TestPairedKeyTextIsHeldForItsChat(t *testing.T) {
	store, err := openTextStore(textStoreDir(t.TempDir()), "owner", &fakeTextKeys{})
	if err != nil {
		t.Fatal(err)
	}
	paired := inference.Subject{Account: "owner", Program: remote.SubjectPrefix + strings.Repeat("ab", 32)}
	text, digest := chatText(1 << 12)
	if err := store.put(context.Background(), paired, digest, bytes.NewReader(text)); err != nil {
		t.Fatal(err)
	}
	sizes, release := store.holdSized(paired, []string{digest})
	defer release()
	if sizes[0] != int64(len(text)) {
		t.Fatalf("the paired key's text was not held: %v", sizes)
	}
}
