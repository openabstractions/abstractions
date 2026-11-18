package main

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	storageapi "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	casapi "github.com/openabstractions/abstraction-cas/go/api"
	credwire "github.com/openabstractions/abstraction-credentials/go/abstraction/credentials/api"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/go/privatedir/privatetest"
	"github.com/openabstractions/abstraction-identity/listen"
	storageclient "github.com/openabstractions/abstraction-storage/go/client"
	"github.com/openabstractions/abstraction-storage/go/layout"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
	"time"
	"unicode/utf8"

	inference "github.com/openabstractions/abstraction-inference/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	digestfmt "github.com/openabstractions/abstraction-storage/go/digest"
	service "github.com/openabstractions/abstraction-storage/go/service"
)

// fakeTextKeys wraps under one key per account and program, as wrap@1 does.
type fakeTextKeys struct {
	mu      sync.Mutex
	masters map[string][]byte
}

func (k *fakeTextKeys) aead(subject inference.Subject) cipher.AEAD {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.masters == nil {
		k.masters = map[string][]byte{}
	}
	id := subject.Account + "\x00" + subject.Program
	if k.masters[id] == nil {
		m := make([]byte, 32)
		rand.Read(m)
		k.masters[id] = m
	}
	block, _ := aes.NewCipher(k.masters[id])
	a, _ := cipher.NewGCM(block)
	return a
}

func (k *fakeTextKeys) wrap(subject inference.Subject, key, aad []byte) ([]byte, error) {
	a := k.aead(subject)
	nonce := make([]byte, a.NonceSize())
	rand.Read(nonce)
	return a.Seal(nonce, nonce, key, aad), nil
}

func (k *fakeTextKeys) unwrap(subject inference.Subject, wrapped, aad []byte) ([]byte, error) {
	a := k.aead(subject)
	if len(wrapped) < a.NonceSize() {
		return nil, errors.New("mismatch")
	}
	key, err := a.Open(nil, wrapped[:a.NonceSize()], wrapped[a.NonceSize():], aad)
	if err != nil {
		return nil, errTextKeyGone
	}
	return key, nil
}

func (k *fakeTextKeys) revoke() {
	k.mu.Lock()
	k.masters = nil
	k.mu.Unlock()
}

const textOwner = "account-1"

var (
	textApp   = inference.Subject{Account: textOwner, Program: appProgram("opencode")}
	textOther = inference.Subject{Account: textOwner, Program: appProgram("other")}
)

func chatText(n int) ([]byte, string) {
	line := []byte(`{"role":"user","content":"ąčę long chat text "}` + "\n")
	b := bytes.Repeat(line, n/len(line)+1)[:n]
	for !utf8.Valid(b) {
		b = b[:len(b)-1]
	}
	sum := sha256.Sum256(b)
	return b, digestfmt.Hex(sum[:])
}

func newTextStore(t *testing.T) (*textStore, *fakeTextKeys, *time.Time) {
	t.Helper()
	keys := &fakeTextKeys{}
	s, err := openTextStore(textStoreDir(t.TempDir()), textOwner, keys)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	return s, keys, &now
}

func readText(t *testing.T, s *textStore, subject inference.Subject, digest string) ([]byte, inference.ContentOutcome) {
	t.Helper()
	r, outcome := s.open(context.Background(), subject, digest)
	if outcome != inference.ContentResolved {
		return nil, outcome
	}
	defer r.Close()
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return b, outcome
}

func TestStoredTextOwnProgramOnly(t *testing.T) {
	s, keys, _ := newTextStore(t)
	ctx := context.Background()
	text, digest := chatText(200 << 10)
	if err := s.put(ctx, textApp, digest, bytes.NewReader(text)); err != nil {
		t.Fatal(err)
	}
	if got, outcome := readText(t, s, textApp, digest); outcome != inference.ContentResolved || !bytes.Equal(got, text) {
		t.Fatalf("own program: %v", outcome)
	}
	if _, outcome := readText(t, s, textOther, digest); outcome != inference.ContentUnknown {
		t.Fatalf("other program: %v", outcome)
	}
	if got := s.missing(textOther, []string{digest}); len(got) != 1 {
		t.Fatal("another program learns the text is stored")
	}
	stranger := inference.Subject{Account: "account-2", Program: textApp.Program}
	if err := s.put(ctx, stranger, digest, bytes.NewReader(text)); !errors.Is(err, errTextRefused) {
		t.Fatalf("another account stores: %v", err)
	}
	if _, outcome := readText(t, s, stranger, digest); outcome != inference.ContentUnknown {
		t.Fatalf("another account reads: %v", outcome)
	}
	if err := s.put(ctx, inference.Subject{Account: textOwner, Program: "relative.exe"}, digest, bytes.NewReader(text)); !errors.Is(err, errTextRefused) {
		t.Fatalf("an unproven program stores: %v", err)
	}
	s.blocked = func(_ context.Context, subject inference.Subject) bool { return subject.Program == textOther.Program }
	if err := s.put(ctx, textOther, digest, bytes.NewReader(text)); !errors.Is(err, errTextRefused) {
		t.Fatalf("a blocked program stores: %v", err)
	}
	// The same bytes from the other program stay apart from the first.
	s.blocked = nil
	if err := s.put(ctx, textOther, digest, bytes.NewReader(text)); err != nil {
		t.Fatal(err)
	}
	// No plaintext run of the chat on disk.
	files, _ := filepath.Glob(filepath.Join(s.dir, "text-*"))
	for _, f := range files {
		b, _ := os.ReadFile(f)
		if bytes.Contains(b, []byte("long chat text")) {
			t.Fatalf("%s holds plaintext", f)
		}
	}
	if len(files) != 2 {
		t.Fatalf("%d objects on disk", len(files))
	}
	// A wrapping key revoked reads as text the store lacks.
	keys.revoke()
	if _, outcome := readText(t, s, textApp, digest); outcome != inference.ContentUnknown {
		t.Fatalf("revoked key: %v", outcome)
	}
}

func TestStoredTextRefusesWrongBytes(t *testing.T) {
	s, _, _ := newTextStore(t)
	ctx := context.Background()
	text, digest := chatText(1000)
	if err := s.put(ctx, textApp, digest, bytes.NewReader(append(text, 'x'))); !errors.Is(err, errTextMismatch) {
		t.Fatalf("mismatch: %v", err)
	}
	png := append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 100)...)
	sum := sha256.Sum256(png)
	if err := s.put(ctx, textApp, digestfmt.Hex(sum[:]), bytes.NewReader(png)); !errors.Is(err, errTextNotText) {
		t.Fatalf("picture: %v", err)
	}
	// A write that fails part way, as a full disk does, leaves nothing.
	failing := io.MultiReader(bytes.NewReader(text[:500]), iotestErr{})
	if err := s.put(ctx, textApp, digest, failing); err == nil {
		t.Fatal("a failed write stored")
	}
	if files, _ := filepath.Glob(filepath.Join(s.dir, "text-*")); len(files) != 0 {
		t.Fatalf("left %v", files)
	}
}

type iotestErr struct{}

func (iotestErr) Read([]byte) (int, error) {
	return 0, errors.New("There is not enough space on the disk.")
}

func TestStoredTextExpiryAndRestart(t *testing.T) {
	s, keys, now := newTextStore(t)
	ctx := context.Background()
	text, digest := chatText(100 << 10)
	if err := s.put(ctx, textApp, digest, bytes.NewReader(text)); err != nil {
		t.Fatal(err)
	}
	release := s.hold(textApp, []string{digest})
	*now = now.Add(service.RequestRetention + time.Minute)
	if n, _ := s.sweep(); n != 0 {
		t.Fatal("a held object went")
	}
	release()
	if n, _ := s.sweep(); n != 0 {
		t.Fatal("an object went at once after its request ended")
	}
	*now = now.Add(service.RequestRetention)
	if n, _ := s.sweep(); n != 1 {
		t.Fatal("an expired object stayed")
	}
	if _, outcome := readText(t, s, textApp, digest); outcome != inference.ContentUnknown {
		t.Fatalf("expired: %v", outcome)
	}
	if err := s.put(ctx, textApp, digest, bytes.NewReader(text)); err != nil {
		t.Fatal(err)
	}
	again, err := openTextStore(s.dir, textOwner, keys)
	if err != nil {
		t.Fatal(err)
	}
	if files, _ := filepath.Glob(filepath.Join(again.dir, "text-*")); len(files) != 0 {
		t.Fatalf("restart left %v", files)
	}
	if _, outcome := readText(t, again, textApp, digest); outcome != inference.ContentUnknown {
		t.Fatalf("after restart: %v", outcome)
	}
}

func TestStoredTextManyUploadsAtOnce(t *testing.T) {
	s, _, _ := newTextStore(t)
	ctx := context.Background()
	const n = 400
	var wg sync.WaitGroup
	errs := make(chan error, n)
	digests := make([]string, n)
	for i := range n {
		text, digest := chatText(70<<10 + i)
		digests[i] = digest
		wg.Go(func() { errs <- s.put(ctx, textApp, digest, bytes.NewReader(text)) })
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if missing := s.missing(textApp, digests); len(missing) != 0 {
		t.Fatalf("%d missing", len(missing))
	}
}

func TestStoredTextMeasured(t *testing.T) {
	for _, size := range []int{4 << 20, 64 << 20} {
		s, _, _ := newTextStore(t)
		text, digest := chatText(size)
		start := time.Now()
		if err := s.put(context.Background(), textApp, digest, bytes.NewReader(text)); err != nil {
			t.Fatal(err)
		}
		stored := time.Since(start)
		start = time.Now()
		r, outcome := s.open(context.Background(), textApp, digest)
		if outcome != inference.ContentResolved {
			t.Fatal(outcome)
		}
		n, err := io.Copy(io.Discard, r)
		r.Close()
		if err != nil || n != int64(len(text)) {
			t.Fatal(n, err)
		}
		t.Logf("%s: store %v, read %v", strings.TrimSpace(map[int]string{4 << 20: "4 MiB", 64 << 20: "64 MiB"}[size]), stored, time.Since(start))
	}
}

// Through the published writer: a program uploads 5 MB of chat text
// over content-writer@1 into the composed runtime's store. It stages and
// lands sealed, the program's chat request reads it back, another program
// reads nothing, and a picture upload still lands plain in the content store.
func TestStoredTextThroughThePublishedWriter(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	state := t.TempDir()
	rights := testRights(t, state)
	runtimeOptions, _ := isolatedRuntime(t)
	content, err := composeContent(runtimeOptions, state, rights)
	if err != nil {
		t.Fatal(err)
	}
	if err := content.enableText(textStoreDir(state), textKeysForTest()); err != nil {
		t.Fatal(err)
	}
	var options host.Options
	content.configure(&options)
	for _, action := range []string{contentReadAction, contentWriteAction} {
		if err := rights.policy.RegisterAction(action); err != nil {
			t.Fatal(err)
		}
	}
	server, err := storageservice.Listen(content.endpoint, options.Storage, options.StoragePolicy)
	if err != nil {
		t.Fatal(err)
	}
	if err := server.EnableWriter(options.StorageWritePolicy, options.StorageWriteLimit, casapi.FileStore{}, options.StorageWriteRecordPath); err != nil {
		server.Close()
		t.Fatal(err)
	}
	if err := server.EnableStaging(options.StorageStaging); err != nil {
		server.Close()
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(func() { cancel(); server.Close() })
	go func() { _ = server.Serve(ctx) }()
	writer := storageclient.NewWriter(content.endpoint)
	subject := inference.Subject{Account: rights.owner, Program: rights.operators[0]}

	text, digest := chatText(5_000_000)
	if stored, err := writer.Write(ctx, requestID(t), digest, bytes.NewReader(text), int64(len(text))); err != nil || stored.Digest != digest {
		t.Fatalf("upload: %+v %v", stored, err)
	}
	if _, ok := content.store.Find(digest); ok {
		t.Fatal("chat text reached the content store")
	}
	read := content.storedText()
	r, outcome := read(ctx, subject, digest)
	if outcome != inference.ContentResolved {
		t.Fatalf("own read: %v", outcome)
	}
	got, err := io.ReadAll(r)
	r.Close()
	if err != nil || !bytes.Equal(got, text) {
		t.Fatalf("own read: %d bytes, %v", len(got), err)
	}
	if _, outcome := read(ctx, otherProgram(subject, "other.exe"), digest); outcome != inference.ContentUnknown {
		t.Fatalf("other program: %v", outcome)
	}
	err = filepath.WalkDir(state, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(path)
		if err == nil && bytes.Contains(b, []byte("long chat text")) {
			t.Errorf("%s holds plaintext", path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	grantInput(t, rights, subject, inference.InputImage, contentWriteAction, contentReadAction)
	picture := digestOf(editInputPNG)
	if _, err := writer.Write(ctx, requestID(t), picture, bytes.NewReader(editInputPNG), int64(len(editInputPNG))); err != nil {
		t.Fatalf("picture upload: %v", err)
	}
	if got, outcome := content.read(inference.WithInputProfile(ctx, inference.InputImage), subject, picture, int64(len(editInputPNG))); outcome != inference.ContentResolved || !bytes.Equal(got, editInputPNG) {
		t.Fatalf("picture read=%v", outcome)
	}
}

// textWriter composes the runtime's content store with the text store and
// serves its published writer.
func textWriter(t *testing.T, guard ...func(*runtimeContent) storageservice.WriterGuard) (*runtimeContent, inference.Subject, string, context.Context) {
	t.Helper()
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	state := t.TempDir()
	rights := testRights(t, state)
	runtimeOptions, _ := isolatedRuntime(t)
	content, err := composeContent(runtimeOptions, state, rights)
	if err != nil {
		t.Fatal(err)
	}
	if err := content.enableText(textStoreDir(state), textKeysForTest()); err != nil {
		t.Fatal(err)
	}
	var options host.Options
	content.configure(&options)
	for _, action := range []string{contentReadAction, contentWriteAction} {
		if err := rights.policy.RegisterAction(action); err != nil {
			t.Fatal(err)
		}
	}
	server, err := storageservice.Listen(content.endpoint, options.Storage, options.StoragePolicy)
	if err != nil {
		t.Fatal(err)
	}
	if err := server.EnableWriter(options.StorageWritePolicy, options.StorageWriteLimit, casapi.FileStore{}, options.StorageWriteRecordPath); err != nil {
		server.Close()
		t.Fatal(err)
	}
	for _, g := range guard {
		if err := server.EnableWriterGuard(g(content)); err != nil {
			server.Close()
			t.Fatal(err)
		}
	}
	if err := server.EnableStaging(options.StorageStaging); err != nil {
		server.Close()
		t.Fatal(err)
	}
	if err := server.EnableRoom(options.StorageRoom); err != nil {
		server.Close()
		t.Fatal(err)
	}
	if err := server.EnableSources(options.StorageSources, options.StoragePresent); err != nil {
		server.Close()
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(func() { cancel(); server.Close() })
	go func() { _ = server.Serve(ctx) }()
	return content, inference.Subject{Account: rights.owner, Program: rights.operators[0]}, state, ctx
}

// Chat text keeps its committed result with its object, so 1,000
// uploads from three writers at once all commit although the writer holds
// at most 256 request records, and a Begin of an identity whose object was
// removed starts a new upload.
func TestStoredTextUploadsUseNoSharedRecords(t *testing.T) {
	content, subject, _, ctx := textWriter(t)
	start := time.Now()
	var wg sync.WaitGroup
	errs := make(chan error, 1000)
	for w := range 3 {
		writer := storageclient.NewWriter(content.endpoint)
		wg.Go(func() {
			for i := w; i < 1000; i += 3 {
				body, _ := chatText(4 << 10)
				text := append([]byte(fmt.Sprintf("upload %d ", i)), body...)
				digest := digestOf(text)
				if _, err := writer.Write(ctx, requestID(t), digest, bytes.NewReader(text), int64(len(text))); err != nil {
					errs <- fmt.Errorf("upload %d: %w", i, err)
					return
				}
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	t.Logf("1,000 uploads in %v", time.Since(start))

	writer := storageclient.NewWriter(content.endpoint)
	text, digest := chatText(9 << 10)
	id := requestID(t)
	if _, err := writer.Write(ctx, id, digest, bytes.NewReader(text), int64(len(text))); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Add(storageservice.RequestRetention + time.Minute)
	content.text.now = func() time.Time { return now }
	if n, _ := content.text.sweep(); n < 1 {
		t.Fatal("the sweep removed nothing")
	}
	begun, err := writer.Begin(ctx, id, digest, int64(len(text)))
	if err != nil || begun.Outcome.String() != "started" {
		t.Fatalf("Begin after removal: %+v %v", begun, err)
	}
	_ = subject
}

// Through the real start: an isolated runtime with its own state
// and its credentials holder's own test store takes 5 MB of chat text over
// the published writer, seals it under a wrap@1 key, and reads it back for
// the uploading program only.
func TestStoredTextThroughTheRuntimeStart(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current platform")
	}
	opened := make(chan *textStore, 1)
	textStoreStarted = func(s *textStore) { opened <- s }
	t.Cleanup(func() { textStoreStarted = nil })
	name := fmt.Sprintf("text-%d-%d", os.Getpid(), endpointSeq.Add(1))
	state := filepath.Join(privatetest.Dir(t), "private")
	if err := layout.Ensure(state, state); err != nil {
		t.Fatal(err)
	}
	options, err := parseFixtureRuntime([]string{"--isolated", name, "--state-dir", state, "--without-models", "--endpoint", fullEndpoint(t, name+"-runtime"), "--log-endpoint", fullEndpoint(t, name+"-logging"), "--config-endpoint", fullEndpoint(t, name+"-config"), "--jobs-endpoint", fullEndpoint(t, name+"-jobs")})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), runtimeWait)
	defer cancel()
	ready, done := make(chan struct{}), make(chan error, 1)
	go func() { done <- runRuntimeReady(ctx, options, func() error { close(ready); return nil }) }()
	select {
	case <-ready:
	case err := <-done:
		t.Fatalf("isolated runtime: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	defer func() {
		cancel()
		if err := awaitStopped(t, done, "isolated runtime"); err != nil && !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
	}()
	var store *textStore
	select {
	case store = <-opened:
	default:
		t.Fatal("the runtime opened no text store")
	}
	keys, ok := store.keys.(holderTextKeys)
	if !ok {
		t.Fatalf("keys %T, want the credentials holder", store.keys)
	}
	// Stored text is sealed with a key the platform credential store
	// keeps; a machine without one stores no chat text and its chats stay
	// inline.
	if r := keys.holder.WrapKey(credwire.Subject{Account: store.owner, Program: testProgram(t)}, textWrapScope, make([]byte, 32), nil); r.Outcome == credwire.WrapKeyOutcomeUnavailable {
		t.Skip("not run: this machine has no platform credential store to seal stored text")
	}
	endpoint, err := runtimeContentEndpoint(options)
	if err != nil {
		t.Fatal(err)
	}
	text, digest := chatText(5_000_000)
	if stored, err := storageclient.NewWriter(endpoint).Write(ctx, requestID(t), digest, bytes.NewReader(text), int64(len(text))); err != nil || stored.Digest != digest {
		t.Fatalf("upload: %+v %v", stored, err)
	}
	r, outcome := store.open(ctx, inference.Subject{Account: store.owner, Program: testProgram(t)}, digest)
	if outcome != inference.ContentResolved {
		t.Fatalf("own read: %v", outcome)
	}
	got, err := io.ReadAll(r)
	r.Close()
	if err != nil || !bytes.Equal(got, text) {
		t.Fatalf("own read: %d bytes, %v", len(got), err)
	}
	if _, outcome := store.open(ctx, inference.Subject{Account: store.owner, Program: appProgram("other")}, digest); outcome != inference.ContentUnknown {
		t.Fatalf("other program: %v", outcome)
	}
	files, _ := filepath.Glob(filepath.Join(store.dir, "text-*"))
	for _, f := range files {
		b, _ := os.ReadFile(f)
		if bytes.Contains(b, []byte("long chat text")) {
			t.Fatalf("%s holds plaintext", f)
		}
	}
}

// textDisk is a disk of capacity bytes holding only the text store's
// objects, with no floor: the write guard's view for the tests below.
func textDisk(capacity int64) func(*runtimeContent) storageservice.WriterGuard {
	return func(c *runtimeContent) storageservice.WriterGuard {
		return storageservice.WriterGuard{
			Space: func() (int64, int64, bool) {
				c.text.mu.Lock()
				defer c.text.mu.Unlock()
				free := capacity
				for _, obj := range c.text.objects {
					free -= obj.size
				}
				return free, 0, true
			},
			Budget:     func(context.Context) (int64, bool) { return 0, false },
			Ledger:     casapi.FileStore{},
			LedgerPath: filepath.Join(c.store.Root(), "writer-ledger.json"),
		}
	}
}

func textOf(i, size int) ([]byte, string) {
	body, _ := chatText(size)
	text := append([]byte(fmt.Sprintf("chat %d ", i)), body...)[:size]
	return text, digestOf(text)
}

// Another program's idle text fills the disk to its floor. A long
// chat upload still commits: storage frees the oldest idle text first and
// never text a running request names or reads.
func TestStoredTextMakesRoomFromIdleText(t *testing.T) {
	const size = 256 << 10
	content, subject, _, ctx := textWriter(t, textDisk(4*size))
	flooder := inference.Subject{Account: subject.Account, Program: appProgram("flooder")}
	clock := time.Now()
	content.text.now = func() time.Time { return clock }
	var digests []string
	for i := range 4 {
		text, digest := textOf(i, size)
		if err := content.text.put(ctx, flooder, digest, bytes.NewReader(text)); err != nil {
			t.Fatal(err)
		}
		content.text.hold(flooder, []string{digest})() // a request used it
		digests = append(digests, digest)
		clock = clock.Add(time.Second)
	}
	// The flooder's oldest text is named by a running request, the next is
	// being read.
	content.text.named = func() (map[string]bool, bool) { return map[string]bool{digests[0]: true}, true }
	reading, outcome := content.text.open(ctx, flooder, digests[1])
	if outcome != inference.ContentResolved {
		t.Fatal(outcome)
	}
	defer reading.Close()

	text, digest := textOf(100, 2*size)
	if _, err := storageclient.NewWriter(content.endpoint).Write(ctx, requestID(t), digest, bytes.NewReader(text), int64(len(text))); err != nil {
		t.Fatalf("the long chat upload: %v", err)
	}
	if got := content.text.missing(flooder, digests); len(got) != 2 || got[0] != digests[2] || got[1] != digests[3] {
		t.Fatalf("removed %v, want the two idle objects", got)
	}
	if got, err := io.ReadAll(reading); err != nil || len(got) != size {
		t.Fatalf("the open read: %d bytes, %v", len(got), err)
	}

	// A request now names the long chat too. Nothing is left to free: the
	// next upload reads exhausted, and the named and read text stays.
	long := digest
	content.text.named = func() (map[string]bool, bool) { return map[string]bool{digests[0]: true, long: true}, true }
	text, digest = textOf(101, 2*size)
	var refused *storageclient.OutcomeError
	if _, err := storageclient.NewWriter(content.endpoint).Write(ctx, requestID(t), digest, bytes.NewReader(text), int64(len(text))); !errors.As(err, &refused) || refused.Outcome != "exhausted" {
		t.Fatalf("with nothing to free: %v", err)
	}
	if got := content.text.missing(flooder, digests[:2]); len(got) != 0 {
		t.Fatalf("removed named or read text: %v", got)
	}
}

// The reverse: a program that uploads without pause makes another program's
// idle text go, and that program uploads it again after content:unknown;
// its running request, which names its text, keeps it.
func TestStoredTextFloodNeverFailsARunningRequest(t *testing.T) {
	const size = 128 << 10
	content, subject, _, ctx := textWriter(t, textDisk(4*size))
	other := inference.Subject{Account: subject.Account, Program: appProgram("other")}
	running, runningDigest := textOf(0, size)
	idle, idleDigest := textOf(1, size)
	for _, x := range []struct {
		text   []byte
		digest string
	}{{running, runningDigest}, {idle, idleDigest}} {
		if err := content.text.put(ctx, other, x.digest, bytes.NewReader(x.text)); err != nil {
			t.Fatal(err)
		}
		content.text.hold(other, []string{x.digest})() // a request used it
	}
	content.text.named = func() (map[string]bool, bool) { return map[string]bool{runningDigest: true}, true }
	writer := storageclient.NewWriter(content.endpoint)
	for i := range 6 {
		text, digest := textOf(10+i, size)
		if _, err := writer.Write(ctx, requestID(t), digest, bytes.NewReader(text), int64(len(text))); err != nil {
			var refused *storageclient.OutcomeError
			if !errors.As(err, &refused) || refused.Outcome != "exhausted" {
				t.Fatalf("flood upload %d: %v", i, err)
			}
		}
	}
	if _, outcome := readText(t, content.text, other, runningDigest); outcome != inference.ContentResolved {
		t.Fatalf("the running request's text: %v", outcome)
	}
	if _, outcome := readText(t, content.text, other, idleDigest); outcome != inference.ContentUnknown {
		t.Fatalf("the idle text stayed: %v", outcome)
	}
	// The other program uploads its idle text again and reads it.
	if err := content.text.put(ctx, other, idleDigest, bytes.NewReader(idle)); err != nil {
		t.Fatalf("upload again: %v", err)
	}
	if got, outcome := readText(t, content.text, other, idleDigest); outcome != inference.ContentResolved || !bytes.Equal(got, idle) {
		t.Fatalf("read again: %v", outcome)
	}
}

// The model host reads a program's stored chat
// text through content-reader@1 only while a running request relayed to it
// names the text, and the text is held while it reads.
func TestStoredTextReadByTheRelayedModelHost(t *testing.T) {
	content, subject, _, ctx := textWriter(t)
	writerProgram := inference.Subject{Account: subject.Account, Program: appProgram("opencode")}
	text, digest := textOf(1, 300<<10)
	if err := content.text.put(ctx, writerProgram, digest, bytes.NewReader(text)); err != nil {
		t.Fatal(err)
	}
	var relayedNow atomic.Bool
	relayed := func(peer *identity.Peer, named string) (inference.Subject, bool) {
		return writerProgram, relayedNow.Load() && named == digest
	}
	content.relayed.Store(&relayed)
	reader := storageclient.NewWithTransport(listen.FrameClient{Endpoint: content.endpoint, Server: fixtureServer(content.endpoint)})

	if opened, err := storageapi.NewContentReaderClient(reader.Transport().WithContext(ctx)).Open(digest); err != nil || opened.Outcome.String() == "opened" {
		t.Fatalf("no relayed request: %+v %v", opened, err)
	}
	relayedNow.Store(true)
	var got bytes.Buffer
	if _, err := reader.ReadVerified(ctx, digest, &got); err != nil || !bytes.Equal(got.Bytes(), text) {
		t.Fatalf("relayed read: %d bytes, %v", got.Len(), err)
	}
	opened, err := storageapi.NewContentReaderClient(reader.Transport().WithContext(ctx)).Open(digest)
	if err != nil || opened.Outcome.String() != "opened" {
		t.Fatalf("open: %+v %v", opened, err)
	}
	later := time.Hour // a clock moved past every retention, no wait
	content.text.now = func() time.Time { return time.Now().Add(later) }
	if n := content.text.makeRoom(textProgram{}, 1<<30); n != 0 {
		t.Fatalf("freed %d bytes of text being read", n)
	}
	if _, err := storageapi.NewContentReaderClient(reader.Transport().WithContext(ctx)).Close(opened.Resource.Handle); err != nil {
		t.Fatal(err)
	}
	relayedNow.Store(false)
	if opened, err := storageapi.NewContentReaderClient(reader.Transport().WithContext(ctx)).Open(digest); err != nil || opened.Outcome.String() == "opened" {
		t.Fatalf("after the request ended: %+v %v", opened, err)
	}
}

// productionGuard is the runtime's write guard over the real volume.
func productionGuard(c *runtimeContent) storageservice.WriterGuard {
	return storageservice.WriterGuard{
		Space:      func() (int64, int64, bool) { return contentFloor(c.store.Root()) },
		Budget:     func(context.Context) (int64, bool) { return 0, false },
		Ledger:     casapi.BoundedFileStore{MaxBytes: storageservice.MaxRecordFileBytes},
		LedgerPath: filepath.Join(c.store.Root(), "writer-ledger.json"),
	}
}

// TestStoredTextUploadSpeedMeasured times a 24 MiB chat in 24 lists of
// 1 MiB through the published writer with the runtime's write guard, by
// phase, and a second turn of a few new messages.
func TestStoredTextUploadSpeedMeasured(t *testing.T) {
	content, _, _, ctx := textWriter(t, productionGuard)
	writer := storageclient.NewWriter(content.endpoint)
	var begin, appendT, commit time.Duration
	upload := func(i, size int) {
		text, digest := textOf(i, size)
		id := requestID(t)
		at := time.Now()
		begun, err := writer.Begin(ctx, id, digest, int64(len(text)))
		if err != nil || begun.Outcome.String() != "started" {
			t.Fatalf("begin %d: %+v %v", i, begun, err)
		}
		begin += time.Since(at)
		at = time.Now()
		for off := 0; off < len(text); off += 64 << 10 {
			end := min(off+64<<10, len(text))
			if r, err := writer.Append(ctx, *begun.Upload, int64(off), text[off:end]); err != nil || r.Outcome.String() != "accepted" {
				t.Fatalf("append %d: %+v %v", i, r, err)
			}
		}
		appendT += time.Since(at)
		at = time.Now()
		if r, err := writer.Commit(ctx, *begun.Upload); err != nil || r.Outcome.String() != "committed" {
			t.Fatalf("commit %d: %+v %v", i, r, err)
		}
		commit += time.Since(at)
	}
	start := time.Now()
	for i := range 24 {
		upload(i, 1<<20)
	}
	t.Logf("24 MiB in 24 lists: %v (begin %v, append %v, commit %v)", time.Since(start), begin, appendT, commit)
	begin, appendT, commit = 0, 0, 0
	start = time.Now()
	upload(100, 8<<10)
	t.Logf("second turn, 8 KiB: %v (begin %v, append %v, commit %v)", time.Since(start), begin, appendT, commit)
}

// textKeysForTest is the key holder textWriter starts with.
var textKeysForTest = func() textKeys { return &fakeTextKeys{} }

type failingWrapKeys struct{ fakeTextKeys }

func (*failingWrapKeys) wrap(inference.Subject, []byte, []byte) ([]byte, error) {
	return nil, errors.New("stored text: wrap@1 unavailable")
}

// When sealed staging cannot start, no byte of the text reaches
// the disk in plain form and the upload is refused.
func TestStoredTextNeverStagesPlainWhenSealingFails(t *testing.T) {
	textKeysForTest = func() textKeys { return &failingWrapKeys{} }
	t.Cleanup(func() { textKeysForTest = func() textKeys { return &fakeTextKeys{} } })
	content, _, state, ctx := textWriter(t)
	text, digest := textOf(1, 200<<10)
	_, err := storageclient.NewWriter(content.endpoint).Write(ctx, requestID(t), digest, bytes.NewReader(text), int64(len(text)))
	if err == nil {
		t.Fatal("upload stored without sealing")
	}
	t.Logf("refusal: %v", err)
	_ = filepath.WalkDir(state, func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if b, err := os.ReadFile(path); err == nil && bytes.Contains(b, text[:4096]) {
				t.Errorf("chat text staged in plain form at %s", path)
			}
		}
		return nil
	})
}

// A block set while chat text uploads stops it at the next call: the
// following Append and the Commit are refused and nothing is stored.
func TestStoredTextBlockMidUploadStopsAtNextCall(t *testing.T) {
	content, subject, _, ctx := textWriter(t)
	writer := storageclient.NewWriter(content.endpoint)
	text, digest := textOf(7, 256<<10)
	begun, err := writer.Begin(ctx, requestID(t), digest, int64(len(text)))
	if err != nil || begun.Upload == nil {
		t.Fatalf("begin: %+v %v", begun, err)
	}
	if r, err := writer.Append(ctx, *begun.Upload, 0, text[:64<<10]); err != nil || r.Outcome.String() != "accepted" {
		t.Fatalf("first append: %+v %v", r, err)
	}
	if err := content.rights.policy.Set(rwire.Subject{Account: subject.Account, Program: subject.Program}, contentWriteAction, textResource, false); err != nil {
		t.Fatal(err)
	}
	if r, err := writer.Append(ctx, *begun.Upload, 64<<10, text[64<<10:128<<10]); err == nil && r.Outcome.String() == "accepted" {
		t.Fatal("append after the block was accepted")
	}
	if r, err := writer.Commit(ctx, *begun.Upload); err == nil && r.Outcome.String() == "committed" {
		t.Fatal("commit after the block stored the text")
	}
	if got := content.text.missing(subject, []string{digest}); len(got) != 1 {
		t.Fatal("blocked text is stored")
	}
}

// A script host's subject covers every script it runs, so it stores no chat
// text; an application's own program, the ComfyUI helper included, does.
func TestStoredTextRefusesScriptHosts(t *testing.T) {
	s, _, _ := newTextStore(t)
	dir := t.TempDir()
	for _, c := range []struct {
		program string
		admit   bool
	}{
		{filepath.Join(dir, "Python312", "python.exe"), false},
		{filepath.Join(dir, "node", "node.exe"), false},
		{filepath.Join(dir, "OpenCode", "opencode.exe"), true},
		{filepath.Join(dir, "Claude", "claude.exe"), true},
		{filepath.Join(dir, "OpenAbstractions for ComfyUI", "oa-comfyui-helper.exe"), true},
	} {
		subject := inference.Subject{Account: textOwner, Program: c.program}
		text, digest := textOf(len(c.program), 8<<10)
		err := s.put(context.Background(), subject, digest, bytes.NewReader(text))
		if c.admit && err != nil || !c.admit && !errors.Is(err, errTextRefused) {
			t.Errorf("%s: put = %v, want admitted %v", filepath.Base(c.program), err, c.admit)
		}
	}
}

// Lists uploaded for a request that has not started stay until a request
// reads them or they expire: making room never takes them, and an upload
// with nothing else to free reads exhausted, the storage message.
func TestStoredTextKeepsListsUntilTheirRequestStarts(t *testing.T) {
	const size = 256 << 10
	content, subject, _, ctx := textWriter(t, textDisk(4*size))
	clock := time.Now()
	content.text.now = func() time.Time { return clock }
	writer := storageclient.NewWriter(content.endpoint)
	var sent []string
	for i := range 6 {
		text, digest := textOf(200+i, size)
		_, err := writer.Write(ctx, requestID(t), digest, bytes.NewReader(text), int64(len(text)))
		clock = clock.Add(time.Second)
		if err == nil {
			sent = append(sent, digest)
			continue
		}
		var refused *storageclient.OutcomeError
		if !errors.As(err, &refused) || refused.Outcome != "exhausted" {
			t.Fatalf("upload %d: %v", i, err)
		}
	}
	if len(sent) == 0 || len(sent) == 6 {
		t.Fatalf("%d of 6 uploads stored; the floor should stop some", len(sent))
	}
	if got := content.text.missing(subject, sent); len(got) != 0 {
		t.Fatalf("lists of a request not yet started were removed: %d", len(got))
	}
	// Once its request has read them they are idle and make room; one the
	// program is told is present by Missing is held again.
	content.text.hold(subject, sent)()
	reader := storageclient.NewWithTransport(listen.FrameClient{Endpoint: content.endpoint, Server: fixtureServer(content.endpoint)})
	if got, err := storageapi.NewContentReaderClient(reader.Transport().WithContext(ctx)).Missing(sent); err != nil || len(got.Missing) != 0 {
		t.Fatalf("Missing: %+v %v", got, err)
	}
	if text, digest := textOf(299, size); true {
		var refused *storageclient.OutcomeError
		if _, err := writer.Write(ctx, requestID(t), digest, bytes.NewReader(text), int64(len(text))); !errors.As(err, &refused) || refused.Outcome != "exhausted" {
			t.Fatalf("lists just reported present were freed: %v", err)
		}
	}
	content.text.hold(subject, sent)()
	text, digest := textOf(300, size)
	if _, err := writer.Write(ctx, requestID(t), digest, bytes.NewReader(text), int64(len(text))); err != nil {
		t.Fatalf("after the request read its lists: %v", err)
	}
}

// Each program's objects take at most its share of the runtime's table, as
// its large requests do: past it, its own oldest idle objects go first, and
// with none idle a new one is refused. Other programs are unaffected.
func TestStoredTextTableBoundedPerProgram(t *testing.T) {
	s, _, _ := newTextStore(t)
	ctx := context.Background()
	flooder := inference.Subject{Account: textOwner, Program: appProgram("flooder")}
	other := inference.Subject{Account: textOwner, Program: appProgram("other")}
	put := func(subject inference.Subject, i int) (string, error) {
		text, digest := textOf(i, 64)
		return digest, s.put(ctx, subject, digest, bytes.NewReader(text))
	}
	first, err := put(flooder, 0)
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i < 3; i++ {
		if _, err := put(flooder, i); err != nil {
			t.Fatal(err)
		}
	}
	// An object's weight counts its file name, whose random part varies in
	// length: the share is the three objects' own weight.
	s.perProgram = s.memory[programOf(keyOf(flooder, ""))]
	if _, err := put(flooder, 3); !errors.Is(err, errTextTableFull) {
		t.Fatalf("a fourth object while none is idle: %v", err)
	}
	if _, err := put(other, 100); err != nil {
		t.Fatalf("another program: %v", err)
	}
	s.hold(flooder, []string{first})()
	if _, err := put(flooder, 4); err != nil {
		t.Fatalf("with an idle object to replace: %v", err)
	}
	if got := s.missing(flooder, []string{first}); len(got) != 1 {
		t.Fatal("the idle object stayed past the program's share")
	}
}

// Missing answers the program's own stored text as present, with no read
// rule of its own.
func TestStoredTextMissingAnswersOwnText(t *testing.T) {
	content, _, _, ctx := textWriter(t)
	text, digest := textOf(9, 2<<20)
	if _, err := storageclient.NewWriter(content.endpoint).Write(ctx, requestID(t), digest, bytes.NewReader(text), int64(len(text))); err != nil {
		t.Fatal(err)
	}
	reader := storageclient.NewWithTransport(listen.FrameClient{Endpoint: content.endpoint, Server: fixtureServer(content.endpoint)})
	got, err := storageapi.NewContentReaderClient(reader.Transport().WithContext(ctx)).Missing([]string{digest})
	if err != nil {
		t.Fatal(err)
	}
	if got.Outcome.String() != "answered" || len(got.Missing) != 0 {
		t.Fatalf("Missing of the program's own stored text: %s %v", got.Outcome, got.Missing)
	}
}

// Valid UTF-8 is chat text whatever its first bytes look like: text that
// begins like an MP3 tag stays sealed in the text store and reads back,
// with or without an audio grant.
func TestStoredTextWithAudioHeadStaysSealed(t *testing.T) {
	for _, granted := range []bool{false, true} {
		t.Run(fmt.Sprintf("audio grant %v", granted), func(t *testing.T) {
			content, subject, _, ctx := textWriter(t)
			if granted {
				grantInput(t, content.rights, subject, inference.InputAudio, contentWriteAction, contentReadAction)
			}
			body, _ := textOf(3, 2<<20)
			text := append([]byte("ID3 tags of the files the tool listed: "), body...)
			digest := digestOf(text)
			_, err := storageclient.NewWriter(content.endpoint).Write(ctx, requestID(t), digest, bytes.NewReader(text), int64(len(text)))
			if _, inStore := content.store.Find(digest); inStore {
				t.Fatal("chat text was published plain into the content store")
			}
			if err != nil {
				t.Fatalf("upload of chat text refused: %v", err)
			}
			if got, outcome := readText(t, content.text, subject, digest); outcome != inference.ContentResolved || !bytes.Equal(got, text) {
				t.Fatalf("own read: %v", outcome)
			}
		})
	}
}

// A picture or audio part whose digest names the caller's stored chat
// text is invalid, never content:unknown, so the client does not upload it
// again and again.
func TestPictureDigestNamingTextIsInvalid(t *testing.T) {
	content, subject, _, ctx := textWriter(t)
	text, digest := textOf(4, 64<<10)
	if err := content.text.put(ctx, subject, digest, bytes.NewReader(text)); err != nil {
		t.Fatal(err)
	}
	for _, profile := range []string{inference.InputImage, inference.InputAudio} {
		if _, outcome := content.read(inference.WithInputProfile(ctx, profile), subject, digest, 1<<20); outcome != inference.ContentIsText {
			t.Errorf("%s naming stored text: %v", profile, outcome)
		}
	}
}

// Text another program keeps waiting, by asking Missing about it, yields to
// this program's upload like idle text.
func TestStoredTextWaitingTextOfAnotherProgramYields(t *testing.T) {
	const size = 256 << 10
	content, subject, _, ctx := textWriter(t, textDisk(2*size))
	other := inference.Subject{Account: subject.Account, Program: appProgram("other")}
	for i := range 2 {
		text, digest := textOf(400+i, size)
		if err := content.text.put(ctx, other, digest, bytes.NewReader(text)); err != nil {
			t.Fatal(err)
		}
		content.text.present(other, digest)
	}
	text, digest := textOf(500, size)
	if _, err := storageclient.NewWriter(content.endpoint).Write(ctx, requestID(t), digest, bytes.NewReader(text), int64(len(text))); err != nil {
		t.Fatalf("upload against another program's waiting text: %v", err)
	}
}

// A program at its share that uploads again makes room from its texts no
// running operation names; a list its own running chat names stays.
func TestStoredTextTableKeepsNamedTexts(t *testing.T) {
	s, _, _ := newTextStore(t)
	ctx := context.Background()
	app := inference.Subject{Account: textOwner, Program: appProgram("chat")}
	put := func(i int) (string, error) {
		text, digest := textOf(i, 64)
		return digest, s.put(ctx, app, digest, bytes.NewReader(text))
	}
	var digests []string
	for i := range 3 {
		d, err := put(i)
		if err != nil {
			t.Fatal(err)
		}
		digests = append(digests, d)
	}
	s.perProgram = s.memory[programOf(keyOf(app, ""))]
	s.hold(app, digests)()
	named := map[string]bool{digests[0]: true}
	s.named = func() (map[string]bool, bool) { return named, true }
	if _, err := put(3); err != nil {
		t.Fatalf("an upload with unnamed texts to replace: %v", err)
	}
	if got := s.missing(app, digests[:1]); len(got) != 0 {
		t.Fatal("the running chat's list was evicted")
	}
	var kept []string
	for _, d := range digests {
		if len(s.missing(app, []string{d})) == 0 {
			kept = append(kept, d)
			named[d] = true
		}
	}
	if _, err := put(4); err != nil && !errors.Is(err, errTextTableFull) {
		t.Fatal(err)
	}
	if got := s.missing(app, kept); len(got) != 0 {
		t.Fatalf("named texts evicted: %v", got)
	}
}

// A stored text whose key the program's key no longer opens reads unknown
// once, and is gone: the program's next upload of it stores it again and
// reads back.
func TestStoredTextWithLostKeyStoresAgain(t *testing.T) {
	s, keys, _ := newTextStore(t)
	ctx := context.Background()
	text, digest := textOf(5, 64)
	if err := s.put(ctx, textApp, digest, bytes.NewReader(text)); err != nil {
		t.Fatal(err)
	}
	keys.revoke()
	if _, outcome := readText(t, s, textApp, digest); outcome != inference.ContentUnknown {
		t.Fatalf("a text whose key is gone reads %v", outcome)
	}
	if got := s.missing(textApp, []string{digest}); len(got) != 1 {
		t.Fatal("the unreadable text still counts as stored")
	}
	if err := s.put(ctx, textApp, digest, bytes.NewReader(text)); err != nil {
		t.Fatal(err)
	}
	if got, outcome := readText(t, s, textApp, digest); outcome != inference.ContentResolved || !bytes.Equal(got, text) {
		t.Fatalf("stored again: %v", outcome)
	}
}
