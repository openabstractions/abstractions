package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	casapi "github.com/openabstractions/abstraction-cas/go/api"
	"github.com/openabstractions/abstraction-download/go/archive"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-identity/listen"
	rightspolicy "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstraction-rights/go/service/enforce"
	storage "github.com/openabstractions/abstraction-storage/go"
	api "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	"github.com/openabstractions/abstraction-storage/go/modelpack"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
)

// archiveKeepBed serves the Storage endpoint over the runtime's model store,
// rights and Asks book, with a local folder as the download archive. The
// model comes through the runtime's download service and packer. panel
// says whether the test program is the bound Panel.
type archiveKeepBed struct {
	t      *testing.T
	digest string
	body   []byte
	plain  string
	entry  string
	call   func(storageservice.ArchiveKeepRequest) storageservice.ArchiveKeepReply
	ticket func() string
}

func newArchiveKeepBed(t *testing.T, panel bool) *archiveKeepBed {
	ctx := t.Context()
	bed := newPackBed(t, nil)
	body := q8GGUF()
	bed.download("model-q8.gguf", body, packTestOperator)
	digest := sha256Digest(body)
	if r := bed.packed(digest); r.result.Outcome != modelpack.IngestPlain {
		t.Fatalf("pack %+v; log:\n%s", r.result, bed.logs)
	}
	plain := bed.entryOf(digest, 1).Representations[0].Path

	folder := t.TempDir()
	archive.UseState(filepath.Join(folder, "archive-state"))
	t.Cleanup(func() { archive.UseState("") })
	t.Cleanup(archive.UseVolumeSpace(func(string) (int64, int64, error) { return 1 << 40, 1 << 41, nil }))
	archiveRoot := filepath.Join(folder, "archive")
	if err := os.MkdirAll(archiveRoot, 0700); err != nil {
		t.Fatal(err)
	}
	if err := archive.SetFolder(ctx, archiveRoot); err != nil {
		t.Fatal(err)
	}

	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	policyPath := filepath.Join(folder, "rights.json")
	policy, err := rightspolicy.LoadDecisionPolicy(policyPath, []string{contentWriteAction, contentRemoveAction})
	if err != nil {
		t.Fatal(err)
	}
	var panels panelRoster
	if panel {
		image, err := openPanelImage(ctx, fileid.Self, program, fileid.RefuseLinks)
		if err != nil {
			t.Fatal(err)
		}
		panels = panelRoster{images: []fileid.Handle{image}, imagePaths: []string{program}}
	}
	rights := &runtimeRights{owner: account.Uid, operators: []string{program}, panels: panels, policy: policy,
		path: policyPath, marker: filepath.Join(folder, "defaults-applied")}
	t.Cleanup(rights.close)
	// The person's lasting Allow of the removal question (STO-W16).
	subject := rwire.Subject{Account: account.Uid, Program: identity.NormalizeSubjectProgram(program)}
	if err := policy.Set(subject, contentRemoveAction, storageservice.RemovalAccount, true); err != nil {
		t.Fatal(err)
	}
	book, err := asks.LoadApplicationBook(filepath.Join(folder, "asks.json"))
	if err != nil {
		t.Fatal(err)
	}
	questions := &runtimeAsks{book: book}
	store, err := storage.NewContentStore(runtimeContentStore, filepath.Join(folder, "store"))
	if err != nil {
		t.Fatal(err)
	}
	owner := func(_ context.Context, peer *identity.Peer, _ string) error {
		if s, err := enforce.SubjectFromPeer(peer); err != nil || s.Account != rights.owner {
			return errors.New("only the fixture account")
		}
		return nil
	}
	read := rights.storageRemovalRead
	if !panel {
		// An operator whose read admission lets it see the archive state.
		read = owner
	}
	endpoint := listen.Endpoint(fmt.Sprintf("archive-keep-%d-%d", os.Getpid(), endpointSeq.Add(1)))
	host, err := storageservice.Listen(endpoint, store, owner)
	if err != nil {
		t.Fatal(err)
	}
	err = host.EnableRemoval(storageservice.RemovalOptions{
		Gate: rights.storageRemovalGate, Read: read, Holds: owner, Grace: 100 * time.Millisecond,
		Sources: func(context.Context) []storageservice.DesignatedSource { return nil },
		InlineAnswer: func(ctx context.Context, peer *identity.Peer, store, digest, observation, occurrence string, size int64) error {
			return questions.answerStorageRemoval(ctx, rights, peer, store, digest, observation, occurrence, size)
		},
		CompleteInline: book.CompleteInlineStorageRemoval,
		WithoutLease:   func(_ context.Context, _ string, effect func() error) error { return effect() },
		Records:        casapi.BoundedFileStore{MaxBytes: storageservice.MaxRecordFileBytes}, RecordPath: filepath.Join(folder, "holds.json"),
		Models: bed.packing.modelStore(),
		ArchiveKeep: bed.packing.archiveKeeper(func(d string) bool { return d == digest },
			func(ctx context.Context, peer *identity.Peer, actor storageservice.ArchiveActor) bool {
				_, ok := rights.archivePanel(ctx, peer, actor)
				return ok
			}),
	})
	if err != nil {
		host.Close()
		t.Fatal(err)
	}
	served, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- host.Serve(served) }()
	t.Cleanup(func() {
		stop()
		_ = host.Close()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	transport := listen.FrameClient{Endpoint: endpoint}
	return &archiveKeepBed{
		t: t, digest: digest, body: body, plain: plain,
		entry: filepath.Join(archiveRoot, "sha256", strings.TrimPrefix(digest, "sha256:")),
		call: func(request storageservice.ArchiveKeepRequest) storageservice.ArchiveKeepReply {
			t.Helper()
			reply, err := storageservice.ArchiveKeep(ctx, transport, request)
			if err != nil {
				t.Fatal(err)
			}
			return reply
		},
		// The Storage page's removal ticket for the model file (monitor
		// storage_removal.go).
		ticket: func() string {
			t.Helper()
			page, err := api.NewInventorySourceClient(transport.WithContext(ctx)).Verify(packageStoreName + "/" + digest)
			if err != nil || page.Outcome != api.SourcePageOutcomePage || len(page.Objects) != 1 {
				t.Fatalf("no removal ticket: %+v %v", page, err)
			}
			return page.Objects[0].Object.Locator
		},
	}
}

// read waits with each answer's token, as the Storage page does, until done
// accepts an answer.
func (b *archiveKeepBed) read(reply storageservice.ArchiveKeepReply, done func(storageservice.ArchiveKeepReply) bool) storageservice.ArchiveKeepReply {
	b.t.Helper()
	for deadline := testWaitDeadline(b.t); !done(reply); {
		if reply.Outcome != "answered" && reply.Outcome != storageservice.ArchiveKeepVerifying || time.Now().After(deadline) {
			b.t.Fatalf("archive state: %+v", reply)
		}
		reply = b.call(storageservice.ArchiveKeepRequest{Action: storageservice.ArchiveKeepRead, Digest: b.digest, Seen: reply.Token})
	}
	return reply
}

// removal is the outcome of the Storage page's "Remove from this PC". busy
// says a process held the PC copy open and the model kept it; the person
// clicks again, and so does removal until the test's deadline.
func (b *archiveKeepBed) removal() string {
	b.t.Helper()
	for deadline := testWaitDeadline(b.t); ; {
		got := b.removeOnce()
		if got != api.RemoveOutcomeBusy.String() || time.Now().After(deadline) {
			return got
		}
	}
}

func (b *archiveKeepBed) removeOnce() string {
	b.t.Helper()
	reply := b.call(storageservice.ArchiveKeepRequest{Action: storageservice.ArchiveKeepRemove, Target: b.ticket()})
	if reply.Outcome != storageservice.ArchiveKeepVerifying {
		return reply.Outcome
	}
	return b.read(reply, func(r storageservice.ArchiveKeepReply) bool {
		return r.Removal != "" && r.Removal != storageservice.ArchiveKeepVerifying
	}).Removal
}

// m-2 (decisions/RULING-2026-12-05-big-batch.md section 2): a model OA
// downloaded into its model store is kept in the download archive from the
// Storage page, and its PC copy is removed only after the person's click
// hashes the archive copy in full. The recorded hash only shows the copy as
// kept. Reads wait on the archive's events and on the removal's end.
func TestStorageRemovesThePCCopyOnlyAfterRehashingTheArchiveCopy(t *testing.T) {
	b := newArchiveKeepBed(t, true)
	if got := b.call(storageservice.ArchiveKeepRequest{Action: storageservice.ArchiveKeepRead, Digest: b.digest}); got.Outcome != "answered" || got.State != archive.KeptAbsent {
		t.Fatalf("read before the copy: %+v", got)
	}
	b.read(b.call(storageservice.ArchiveKeepRequest{Action: storageservice.ArchiveKeepCopy, Digest: b.digest}),
		func(r storageservice.ArchiveKeepReply) bool { return r.State == archive.KeptInArchive })
	if got, err := os.ReadFile(b.entry); err != nil || !bytes.Equal(got, b.body) {
		t.Fatalf("the archive's copy differs: %v", err)
	}

	// The archive copy is rewritten in place with its size and time kept: the
	// recorded hash still shows it as kept, and the click's hash refuses it.
	info, err := os.Stat(b.entry)
	if err != nil {
		t.Fatal(err)
	}
	rewrite := func(content []byte) {
		t.Helper()
		if err := os.WriteFile(b.entry, content, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(b.entry, info.ModTime(), info.ModTime()); err != nil {
			t.Fatal(err)
		}
	}
	damaged := bytes.Clone(b.body)
	damaged[len(damaged)/2] ^= 0xff
	rewrite(damaged)
	if got := b.call(storageservice.ArchiveKeepRequest{Action: storageservice.ArchiveKeepRead, Digest: b.digest}); got.State != archive.KeptInArchive {
		t.Fatalf("the recorded hash no longer shows the copy: %+v", got)
	}
	if got := b.removal(); got != "not_kept" {
		t.Fatalf("removal over a changed archive copy: %s", got)
	}
	if _, err := os.Stat(b.plain); err != nil {
		t.Fatalf("a refused removal touched the PC copy: %v", err)
	}

	rewrite(b.body)
	if got := b.removal(); got != api.RemoveOutcomeRemoved.String() {
		t.Fatalf("removal with the archive copy: %s", got)
	}
	if _, err := os.Stat(b.plain); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the PC copy stayed: %v", err)
	}
	if got, err := os.ReadFile(b.entry); err != nil || !bytes.Equal(got, b.body) {
		t.Fatalf("the archive's copy did not stay: %v", err)
	}
}

// m-2: copying writes to the person's archive, so it needs the Panel
// admission archive restore uses. An operator whose read admission shows it
// the archive state is refused the copy.
func TestStorageArchiveCopyNeedsThePanelAdmission(t *testing.T) {
	b := newArchiveKeepBed(t, false)
	if got := b.call(storageservice.ArchiveKeepRequest{Action: storageservice.ArchiveKeepRead, Digest: b.digest}); got.Outcome != "answered" || got.State != archive.KeptAbsent {
		t.Fatalf("read: %+v", got)
	}
	if got := b.call(storageservice.ArchiveKeepRequest{Action: storageservice.ArchiveKeepCopy, Digest: b.digest}); got.Outcome != "forbidden" {
		t.Fatalf("copy by a reader that is not the Panel: %+v", got)
	}
	if got := b.call(storageservice.ArchiveKeepRequest{Action: storageservice.ArchiveKeepRead, Digest: b.digest}); got.State != archive.KeptAbsent {
		t.Fatalf("a refused copy started: %+v", got)
	}
}
