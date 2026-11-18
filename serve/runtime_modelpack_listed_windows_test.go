package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	askwire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	download "github.com/openabstractions/abstraction-download/go"
	request "github.com/openabstractions/abstraction-download/go/abstraction/download/request"
	api "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
	"github.com/openabstractions/abstraction-provider-kit/go/modelplace"
	router "github.com/openabstractions/abstraction-router/go"
	"github.com/openabstractions/abstraction-storage/go/modelpack"
)

// listedBed is the pack bed with a packer held back until release, a
// short retry after each deferral, and plain files replaced once a
// package's fill is proven.
type listedBed struct {
	*packBed
	free   *atomic.Int64
	policy *modelpack.PackPolicy
}

func newListedBed(t *testing.T, edit func(*packingSetup)) *listedBed {
	t.Helper()
	free := &atomic.Int64{}
	policy := modelpack.DefaultPackPolicy()
	policy.RetryAfterMS = 20
	policy.ReplacePlain = true
	b := newPackBed(t, func(s *packingSetup) {
		s.free = func(string) (int64, error) { return free.Load(), nil }
		s.policy = &policy
		// A held-back pack defers again on each retry; those results are
		// dropped so the bed's result queue never fills.
		report := s.onResult
		s.onResult = func(f modelpack.IngestFile, r modelpack.IngestResult) {
			if r.Outcome != modelpack.IngestDeferred {
				report(f, r)
			}
		}
		if edit != nil {
			edit(s)
		}
	})
	return &listedBed{packBed: b, free: free, policy: &policy}
}

// release lets the held-back packer run.
func (b *listedBed) release() { b.free.Store(1 << 40) }

// listed counts digest in what the runtime tells the router OA's model
// store holds.
func heldTimes(p *runtimePacking, digest string) int {
	n := 0
	for _, h := range p.packagesHeld() {
		if h.Digest == digest {
			n++
		}
	}
	return n
}

// result waits for the first pack result of digest past any deferral.
func (b *listedBed) result(digest string) packResult {
	b.t.Helper()
	for {
		select {
		case r := <-b.results:
			if r.file.Digest == digest && r.result.Outcome != modelpack.IngestDeferred {
				return r
			}
		case <-b.t.Context().Done():
			b.t.Fatalf("no pack result for %s; log:\n%s", digest, b.logs)
		}
	}
}

// load fills digest as a provider host loads it, from the representation
// its loader chooses, proves the fill and reports which kind it read.
func (b *listedBed) load(digest string, size int64) string {
	b.t.Helper()
	loader, err := modelpack.OpenLoader(modelplace.ModelStoreIn(b.state), modelpack.LoaderOptions{Context: b.t.Context(), Name: "provider", Conditions: mainsCores{}, Logf: b.logs.logf})
	if err != nil {
		b.t.Fatal(err)
	}
	if rep, ok := loader.Package(digest); ok {
		s, _, err := loader.Fill(context.Background(), rep, digest, size, nil)
		if err != nil {
			b.t.Fatal(err)
		}
		loader.Prove(s, rep, nil)
		s.Close()
		loader.Wait()
		return rep.Kind
	}
	c, _ := b.catalogue()
	rep, ok := c.Choose(nil, digest, false)
	if !ok {
		b.t.Fatalf("no representation of %s to load; log:\n%s", digest, b.logs)
	}
	got, err := os.ReadFile(rep.Path)
	if err != nil || fmt.Sprintf("sha256:%x", sha256.Sum256(got)) != digest {
		b.t.Fatalf("the plain file %s does not hold %s: %v", rep.Path, digest, err)
	}
	return rep.Kind
}

// settled runs the runtime's settle pass on the bed's state, with no app
// reading any file by path, and reports the files on disk of digest.
func (b *listedBed) settled(digest string) []string {
	b.t.Helper()
	_, catalogue, err := newRuntimePacking(b.logs.logf).open(packingSetup{ctx: b.t.Context(), state: b.state, policy: b.policy})
	if err != nil {
		b.t.Fatal(err)
	}
	if _, err := catalogue.Settle(); err != nil {
		b.t.Fatal(err)
	}
	e, _ := catalogue.Lookup(digest)
	var files []string
	for _, r := range e.Representations {
		if _, err := os.Stat(r.Path); err == nil && !slices.Contains(files, r.Path) {
			files = append(files, r.Path)
		}
	}
	return files
}

// A model OA's own program downloads is listed, and a loader fills it from
// its plain file, as soon as its download is proven while the packer waits
// for memory. Once the pack ends and a load proves the package, the plain
// file leaves: one file is on disk and the model is listed once.
func TestRuntimeListsAProvenDownloadBeforeItsPack(t *testing.T) {
	b := newListedBed(t, nil)
	body := bf16Safetensors()
	digest := sha256Digest(body)
	b.download("model.safetensors", body, packTestOperator)
	if n := heldTimes(b.packing, digest); n != 1 {
		t.Fatalf("the proven download is listed %d times; log:\n%s", n, b.logs)
	}
	if kind := b.load(digest, int64(len(body))); kind != modelpack.KindPlain {
		t.Fatalf("the first load read %s", kind)
	}
	b.release()
	if r := b.result(digest); r.result.Outcome != modelpack.IngestPacked {
		t.Fatalf("pack %+v; log:\n%s", r.result, b.logs)
	}
	if n := heldTimes(b.packing, digest); n != 1 {
		t.Fatalf("the packed model is listed %d times", n)
	}
	b.stop()
	if kind := b.load(digest, int64(len(body))); kind != modelpack.KindArchive {
		t.Fatalf("the load after the pack read %s", kind)
	}
	if files := b.settled(digest); len(files) != 1 {
		t.Fatalf("files on disk %v; log:\n%s", files, b.logs)
	}
}

// A restart between the proof and the pack keeps the model listed from its
// plain file.
func TestRuntimeListsAProvenDownloadAfterARestart(t *testing.T) {
	b := newListedBed(t, nil)
	body := bf16Safetensors()
	digest := sha256Digest(body)
	b.download("model.safetensors", body, packTestOperator)
	b.stop()
	again := newRuntimePacking(b.logs.logf)
	if _, _, err := again.open(packingSetup{ctx: t.Context(), state: b.state, policy: b.policy}); err != nil {
		t.Fatal(err)
	}
	if n := heldTimes(again, digest); n != 1 {
		t.Fatalf("after a restart the model is listed %d times; log:\n%s", n, b.logs)
	}
	if kind := b.load(digest, int64(len(body))); kind != modelpack.KindPlain {
		t.Fatalf("the load read %s", kind)
	}
}

// A download whose bytes are not the ones asked for is never proven, and
// nothing is listed.
func TestRuntimeListsNoUnprovenDownload(t *testing.T) {
	b := newListedBed(t, nil)
	body := bf16Safetensors()
	wanted := sha256Digest(append(slices.Clone(body), 0))
	b.files["model.safetensors"] = body
	binding := b.bindingOf(packTestOperator)
	window, err := b.provider.BindBinding(binding).GetHistoryWindow()
	if err != nil {
		t.Fatal(err)
	}
	spec := request.Encode(&request.Request{Artifact: request.Artifact{Digest: wanted, Size: int64(len(body)) + 1},
		Sources: []request.Source{{Scheme: "http", Locator: b.server.URL + "/model.safetensors"}}})
	id := api.RequestIdentity{Key: "model.safetensors", HistoryEpoch: window.HistoryEpoch}
	if v, err := b.provider.BindBinding(binding).Submit(api.Submission{Identity: id, Kind: download.Kind, Spec: spec}); err != nil || v.Outcome != api.AcceptanceOutcomeAccepted {
		t.Fatalf("submit: %+v %v", v, err)
	}
	ops := b.provider.BindOperationsBinding(binding)
	for {
		o, err := ops.ObserveWork(id)
		if err != nil || o.Snapshot == nil {
			t.Fatalf("observe: %+v %v", o, err)
		}
		if o.Snapshot.Failure != nil || o.Snapshot.State == api.WorkStateComplete {
			break
		}
		if t.Context().Err() != nil {
			t.Fatal("the download did not end")
		}
		time.Sleep(20 * time.Millisecond)
	}
	for _, d := range []string{wanted, sha256Digest(body)} {
		if n := heldTimes(b.packing, d); n != 0 {
			t.Fatalf("an unproven download is listed: %s", d)
		}
	}
}

// A model the person removes while the packer waits for it leaves the list,
// and the pack that follows lists nothing again.
func TestRuntimeUnlistsARemovedModelBeforeItsPack(t *testing.T) {
	b := newListedBed(t, nil)
	body := bf16Safetensors()
	digest := sha256Digest(body)
	b.download("model.safetensors", body, packTestOperator)
	store := b.packing.modelStore()
	o, err := store.Observe(context.Background(), digest)
	if err != nil {
		t.Fatalf("the Storage page does not see the model: %v", err)
	}
	if _, err := store.Remove(context.Background(), digest, o.Binding, func() error { return nil }); err != nil {
		t.Fatalf("remove: %v; log:\n%s", err, b.logs)
	}
	if n := heldTimes(b.packing, digest); n != 0 {
		t.Fatalf("the removed model is listed %d times", n)
	}
	b.release()
	r := b.result(digest)
	if r.result.Outcome != modelpack.IngestFailed {
		t.Fatalf("pack of a removed file %+v", r.result)
	}
	if n := heldTimes(b.packing, digest); n != 0 {
		t.Fatalf("the removed model is listed again %d times; log:\n%s", n, b.logs)
	}
}

// A second download of the same model is listed once, and after its pack
// and a proven load no plain copy is left beside the package.
func TestRuntimeListsASecondDownloadOnce(t *testing.T) {
	b := newListedBed(t, nil)
	body := bf16Safetensors()
	digest := sha256Digest(body)
	b.download("first.safetensors", body, packTestOperator)
	b.download("second.safetensors", body, packTestOperator)
	if n := heldTimes(b.packing, digest); n != 1 {
		t.Fatalf("two downloads of one model are listed %d times", n)
	}
	b.release()
	if r := b.result(digest); r.result.Outcome != modelpack.IngestPacked {
		t.Fatalf("pack %+v", r.result)
	}
	b.stop()
	b.load(digest, int64(len(body)))
	if files := b.settled(digest); len(files) != 1 {
		t.Fatalf("files on disk %v; log:\n%s", files, b.logs)
	}
}

// A packer that cannot write its package leaves the model listed from its plain file.
func TestRuntimeListsADownloadWhosePackFails(t *testing.T) {
	b := newListedBed(t, func(s *packingSetup) {
		s.checkSpace = func(string, int64) error { return errors.New("the package folder is full") }
	})
	body := bf16Safetensors()
	digest := sha256Digest(body)
	b.download("model.safetensors", body, packTestOperator)
	b.release()
	for !strings.Contains(b.logs.String(), "the package folder is full") {
		if t.Context().Err() != nil {
			t.Fatalf("the pack never tried; log:\n%s", b.logs)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if n := heldTimes(b.packing, digest); n != 1 {
		t.Fatalf("the model is listed %d times; log:\n%s", n, b.logs)
	}
	if kind := b.load(digest, int64(len(body))); kind != modelpack.KindPlain {
		t.Fatalf("the load read %s", kind)
	}
}

// A model file copied into a file-backed store that no watch covers is
// listed once its hash is done: the refresh that finds it starts a reading,
// the finished reading wakes the next refresh, and that one lists it.
func TestCopiedStoreFileListedOnceHashed(t *testing.T) {
	root := installedFolder(t)
	folder := filepath.Join(root, "lemonade")
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	writeInstalledFixture(t, folder, map[string]map[string]string{})
	stores := &installedStores{}
	t.Cleanup(stores.wait)
	woke := make(chan struct{}, 4)
	refresh := func() []router.HeldObject {
		return stores.current(t.Context(), []string{"lemonade"}, func(err error) { t.Error(err) }, func() { woke <- struct{}{} })
	}
	refresh()
	stores.wait()
	writeInstalledFixture(t, folder, map[string]map[string]string{"copied": {"m/model.gguf": "copied weights"}})
	if held := refresh(); len(held) != 0 {
		t.Fatalf("listed before its hash: %+v", held)
	}
	select {
	case <-woke:
	case <-t.Context().Done():
		t.Fatal("the finished hash woke no refresh")
	}
	if held := refresh(); len(held) != 1 || held[0].Digest != installedDigestOf("copied weights") {
		t.Fatalf("held = %+v", held)
	}
}

// A load that proves OA's own model damaged leaves it out of the list, and
// the runtime tells the person once, also across a restart; another app's
// damaged file gets the sentence that names what the person can do.
func TestRuntimeTellsADamagedModelOnce(t *testing.T) {
	var told []askwire.NotificationRequest
	var refetched []string
	damage := func(state string) *modelDamage {
		return &modelDamage{told: filepath.Join(state, "damage-told"),
			notify: func(_ context.Context, q askwire.NotificationRequest) error { told = append(told, q); return nil },
			// A pass that has no new download bound starts one.
			refetch: func(_ context.Context, d damagedModel, bound string) (refetchState, string, string, error) {
				if bound == "" {
					refetched = append(refetched, d.object)
				}
				return refetchRunning, "", "new-download", nil
			},
			logf: func(string, ...any) {}}
	}
	b := newListedBed(t, nil)
	body := bf16Safetensors()
	digest := sha256Digest(body)
	b.download("model.safetensors", body, packTestOperator)
	e := b.entryOf(digest, 1)
	plain := e.Representations[0].Path
	c, _ := b.catalogue()
	if err := c.MarkPlainDamaged(plain, digest, int64(len(body))); err != nil {
		t.Fatal(err)
	}
	if n := heldTimes(b.packing, digest); n != 0 {
		t.Fatalf("a damaged model is listed %d times", n)
	}
	m := damage(b.state)
	m.pass(t.Context(), c)
	m.pass(t.Context(), c)
	damage(b.state).pass(t.Context(), c)
	if len(told) != 1 || !strings.Contains(told[0].Body, "was damaged on disk. OpenAbstractions is downloading it again.") || len(refetched) != 1 {
		t.Fatalf("told %+v, refetched %v", told, refetched)
	}
	if _, err := os.Stat(plain); err != nil {
		t.Fatalf("the damaged file left before a new one was proven: %v", err)
	}

	other := filepath.Join(t.TempDir(), "other.gguf")
	q := q8GGUF()
	if err := os.WriteFile(other, q, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := c.MarkPlainDamaged(other, sha256Digest(q), int64(len(q))); err != nil {
		t.Fatal(err)
	}
	damage(b.state).pass(t.Context(), c)
	if len(told) != 2 || told[1].Body != "other is damaged on disk. Download it again or replace the file." || len(refetched) != 1 {
		t.Fatalf("told %+v, refetched %v", told, refetched)
	}
}

// With the shipped policy a download of OA's own ends as exactly one file:
// the plain one, listed and loadable. No pack starts, so the model never
// lies on disk twice.
func TestRuntimeKeepsOneFilePerDownload(t *testing.T) {
	shipped := modelpack.DefaultPackPolicy()
	if shipped.ReplacePlain {
		t.Fatal("the shipped policy replaces plain files")
	}
	b := newPackBed(t, func(s *packingSetup) { s.policy = &shipped })
	body := bf16Safetensors()
	digest := sha256Digest(body)
	b.download("model.safetensors", body, packTestOperator)
	e := b.entryOf(digest, 1)
	if e.Representations[0].Kind != modelpack.KindPlain || heldTimes(b.packing, digest) != 1 {
		t.Fatalf("entry %+v", e)
	}
	b.stop()
	select {
	case r := <-b.results:
		t.Fatalf("a pack ran: %+v", r.result)
	default:
	}
	if entries, _ := os.ReadDir(packFolders(b.state).packages); len(entries) != 0 {
		t.Fatalf("a package was written: %v", entries)
	}
}

// A plain file the download archive's queue still copies counts as read:
// with the network folder unreachable no clean-up removes it, and it
// leaves only once its copy has landed.
func TestRuntimeKeepsAPlainFileTheArchiveQueueCopies(t *testing.T) {
	b := newListedBed(t, nil)
	body := bf16Safetensors()
	digest := sha256Digest(body)
	b.download("model.safetensors", body, packTestOperator)
	b.release()
	if r := b.result(digest); r.result.Outcome != modelpack.IngestPacked {
		t.Fatalf("pack %+v", r.result)
	}
	b.stop()
	b.load(digest, int64(len(body)))
	e, _ := (func() (modelpack.CatalogueEntry, bool) { c, _ := b.catalogue(); return c.Lookup(digest) })()
	plain := ""
	for _, r := range e.Representations {
		if r.Kind == modelpack.KindPlain {
			plain = r.Path
		}
	}
	var queue atomic.Pointer[[]string]
	queue.Store(&[]string{plain})
	settle := func() []string {
		readers := pathReaders{jobs: filepath.Dir(plain), view: func() (pathReaderView, error) { return pathReaderView{}, nil },
			queued: func() ([]string, error) { return *queue.Load(), nil }, logf: b.logs.logf}
		_, c, err := newRuntimePacking(b.logs.logf).open(packingSetup{ctx: t.Context(), state: b.state, policy: b.policy, readers: readers})
		if err != nil {
			t.Fatal(err)
		}
		removed, err := c.Settle()
		if err != nil {
			t.Fatal(err)
		}
		return removed
	}
	if removed := settle(); len(removed) != 0 {
		t.Fatalf("removed %v while the archive queue copies it; log:\n%s", removed, b.logs)
	}
	plainBytes, err := os.ReadFile(plain)
	if err != nil || !bytes.Equal(plainBytes, body) {
		t.Fatalf("the queued file is not whole: %v", err)
	}
	queue.Store(&[]string{})
	if removed := settle(); !slices.Equal(removed, []string{plain}) {
		t.Fatalf("removed %v after the copy landed; log:\n%s", removed, b.logs)
	}
}
