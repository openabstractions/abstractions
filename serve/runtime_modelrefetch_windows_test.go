package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	askwire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	download "github.com/openabstractions/abstraction-download/go"
	job "github.com/openabstractions/abstraction-job/go"
	api "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
	"github.com/openabstractions/abstraction-provider-kit/go/modelplace"
	"github.com/openabstractions/abstraction-storage/go/modelfiles"
	"github.com/openabstractions/abstraction-storage/go/modelpack"
)

// refetchBed is a pack bed whose runtime tells damage into told and
// downloads damaged models again through the bed's job service.
type refetchBed struct {
	*listedBed
	mu     sync.Mutex
	told   []askwire.NotificationRequest
	damage *modelDamage
	said   lockedLog
}

func newRefetchBed(t *testing.T) *refetchBed {
	t.Helper()
	r := &refetchBed{}
	r.listedBed = newListedBed(t, func(s *packingSetup) {
		s.jobs = filepath.Join(s.state, "jobs")
		r.damage = &modelDamage{told: filepath.Join(s.state, "damage-told"), logf: r.said.logf,
			notify: func(_ context.Context, q askwire.NotificationRequest) error {
				r.mu.Lock()
				defer r.mu.Unlock()
				r.told = append(r.told, q)
				return nil
			}}
		s.damage = r.damage
	})
	r.packing.refetch.ready(r.provider.SubmitSuccessor)
	r.packing.refetch.programs(r.provider.OperationProgram)
	return r
}

func (r *refetchBed) notices() []askwire.NotificationRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.told)
}

// proveHere binds the object's span record to the file at path in the
// records the lender opens for the runtime's model store, as residencyd's
// fill that hashed it on this computer does.
func (r *refetchBed) proveHere(t *testing.T, digest string, size int64, path string) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	binding, err := modelfiles.FileBinding(f.Fd())
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	spans := make([]string, (size+modelfiles.ChunkSize-1)/modelfiles.ChunkSize)
	for i := range spans {
		spans[i] = strings.Repeat("0", 63) + string("0123456789abcdef"[i%16])
	}
	records, err := modelpack.OpenLenderRecords(t.Context(), modelplace.ModelStoreIn(r.state), filepath.Join(r.state, "residencyd"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := records.Put(t.Context(), modelfiles.SpanRecord{Digest: digest, Length: size, Spans: spans, Bindings: []string{binding}}); err != nil {
		t.Fatal(err)
	}
}

// successors counts the download records that restart op.
func (r *refetchBed) successors(op string) []*job.Record {
	r.t.Helper()
	store, err := job.NewFileStore(filepath.Join(r.state, "jobs"))
	if err != nil {
		r.t.Fatal(err)
	}
	all, err := store.List()
	if err != nil {
		r.t.Fatal(err)
	}
	var out []*job.Record
	for _, rec := range all {
		if from, ok := download.RestartedFrom(rec); ok && from == op {
			out = append(out, rec)
		}
	}
	return out
}

// A changed byte in OA's own model file, proven by a load, starts one new
// download through the download service. Once it is proven the catalogue
// holds only the new file, the damaged one is gone, and the person was
// told once.
func TestDamagedModelIsDownloadedAgainOnce(t *testing.T) {
	b := newRefetchBed(t)
	body := bf16Safetensors()
	digest := sha256Digest(body)
	b.download("model.safetensors", body, packTestOperator)
	e := b.entryOf(digest, 1)
	plain := e.Representations[0].Path
	op := filepath.Base(plain)
	if err := os.Chmod(plain, 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(plain, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte{body[len(body)-1] ^ 0xff}, int64(len(body)-1)); err != nil {
		t.Fatal(err)
	}
	f.Close()
	c, _ := b.catalogue()
	if err := c.MarkPlainDamaged(plain, digest, int64(len(body))); err != nil {
		t.Fatal(err)
	}
	b.damage.pass(t.Context(), c)
	b.damage.pass(t.Context(), c)
	// The new file is recorded; a fill proves it here, as a load does.
	var fresh string
	for fresh == "" {
		if e, ok := c.Lookup(digest); ok {
			for _, r := range e.Representations {
				if !r.Damaged && r.Path != plain {
					fresh = r.Path
				}
			}
		}
		if fresh != "" {
			break
		}
		select {
		case <-waitLimit(t).Done():
			t.Fatalf("the new download was not recorded; log: %s", b.logs)
		case <-time.After(hostTestFilePollInterval):
		}
	}
	if _, err := os.Stat(plain); err != nil {
		t.Fatalf("the damaged file left before the new one was proven here: %v", err)
	}
	b.proveHere(t, digest, int64(len(body)), fresh)
	b.damage.pass(t.Context(), c)
	for {
		if _, err := os.Lstat(plain); os.IsNotExist(err) {
			break
		}
		select {
		case <-waitLimit(t).Done():
			t.Fatalf("the damaged file stayed; log: %s", b.logs)
		case <-time.After(hostTestFilePollInterval):
		}
	}
	if _, err := os.Stat(plain + ".damaged"); err != nil {
		t.Fatalf("the bytes a program wrote into the file were not kept: %v", err)
	}
	b.damage.pass(t.Context(), c)
	if s := b.successors(op); len(s) != 1 || b.restarts() != 1 {
		t.Fatalf("%d new downloads of %s, %d in all", len(s), op, b.restarts())
	}
	got, ok := c.Lookup(digest)
	if !ok || len(got.Representations) != 1 || got.Representations[0].Damaged || got.Representations[0].Path == plain {
		t.Fatalf("entry %+v", got)
	}
	if fresh, err := os.ReadFile(got.Representations[0].Path); err != nil || sha256Digest(fresh) != digest {
		t.Fatalf("the new file is not the model: %v", err)
	}
	told := b.notices()
	if len(told) != 1 || told[0].Body != "model was damaged on disk. OpenAbstractions is downloading it again." {
		t.Fatalf("told %+v", told)
	}
	if notes, _ := os.ReadDir(b.damage.told); len(notes) != 0 {
		t.Fatalf("%d notes of the repaired damage stayed", len(notes))
	}
}

// A damaged file of OA's own that no download record names is fetched by
// nothing, stays on disk, and gets the plain sentence once.
func TestDamagedModelWithoutSourceIsToldPlainly(t *testing.T) {
	b := newRefetchBed(t)
	q := q8GGUF()
	digest := sha256Digest(q)
	path := filepath.Join(t.TempDir(), "orphan.gguf")
	if err := os.WriteFile(path, q, 0o600); err != nil {
		t.Fatal(err)
	}
	c, _ := b.catalogue()
	if err := c.RecordPlain(path, digest, int64(len(q))); err != nil {
		t.Fatal(err)
	}
	if err := c.MarkPlainDamaged(path, digest, int64(len(q))); err != nil {
		t.Fatal(err)
	}
	b.damage.pass(t.Context(), c)
	b.damage.pass(t.Context(), c)
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("the damaged file left: %v", err)
	}
	told := b.notices()
	if len(told) != 1 || told[0].Body != "orphan is damaged on disk. Download it again or replace the file." {
		t.Fatalf("told %+v", told)
	}
	if !strings.Contains(b.said.String(), "no download record") {
		t.Fatalf("the log names no reason: %s", b.said.String())
	}
}

// damageOwn downloads a model as OA, marks its file damaged and answers the
// file, its download's operation and the catalogue.
func (r *refetchBed) damageOwn(t *testing.T) (string, string, string, *modelpack.Catalogue) {
	t.Helper()
	body := bf16Safetensors()
	digest := sha256Digest(body)
	r.download("model.safetensors", body, packTestOperator)
	plain := r.entryOf(digest, 1).Representations[0].Path
	c, _ := r.catalogue()
	if err := c.MarkPlainDamaged(plain, digest, int64(len(body))); err != nil {
		t.Fatal(err)
	}
	return plain, filepath.Base(plain), digest, c
}

// A new download running when the runtime starts again is neither started
// a second time nor told again: it is bound to the damaged file, and passes
// before and after the restart read it from the job store.
func TestDamagedModelDownloadSurvivesARestart(t *testing.T) {
	b := newRefetchBed(t)
	hold := make(chan struct{})
	plain, op, _, c := b.damageOwn(t)
	b.hold.Store(&hold)
	b.damage.pass(t.Context(), c)
	b.damage.pass(t.Context(), c)
	for len(b.successors(op)) == 0 {
		select {
		case <-waitLimit(t).Done():
			t.Fatal("no new download was recorded")
		case <-time.After(hostTestFilePollInterval):
		}
	}
	fetch := &modelRefetch{jobs: filepath.Join(b.state, "jobs"), operator: b.packing.refetch.operator}
	fetch.ready(b.provider.SubmitSuccessor)
	fetch.programs(b.provider.OperationProgram)
	again := &modelDamage{told: b.damage.told, notify: b.damage.notify, logf: b.said.logf, refetch: fetch.fetch}
	again.pass(t.Context(), c)
	again.pass(t.Context(), c)
	if s := b.successors(op); len(s) != 1 {
		t.Fatalf("%d new downloads", len(s))
	}
	if n := b.restarts(); n != 1 {
		t.Fatalf("%d downloads restart another; log: %s", n, b.said.String())
	}
	if told := b.notices(); len(told) != 1 {
		t.Fatalf("told %+v", told)
	}
	if _, err := os.Stat(plain); err != nil {
		t.Fatalf("the damaged file left before the new one was proven: %v", err)
	}
	close(hold)
}

// restarts counts every download record that restarts another.
func (r *refetchBed) restarts() int {
	r.t.Helper()
	store, err := job.NewFileStore(filepath.Join(r.state, "jobs"))
	if err != nil {
		r.t.Fatal(err)
	}
	all, err := store.List()
	if err != nil {
		r.t.Fatal(err)
	}
	n := 0
	for _, rec := range all {
		if _, ok := download.RestartedFrom(rec); ok {
			n++
		}
	}
	return n
}

// A new download the person cancels stays cancelled: the next pass starts
// nothing and tells nothing more, and the damaged file stays.
func TestCancelledDamagedModelDownloadStaysCancelled(t *testing.T) {
	b := newRefetchBed(t)
	hold := make(chan struct{})
	t.Cleanup(func() { close(hold) })
	plain, op, _, c := b.damageOwn(t)
	b.hold.Store(&hold)
	b.damage.pass(t.Context(), c)
	binding := b.bindingOf(packTestOperator)
	window, err := b.provider.BindBinding(binding).GetHistoryWindow()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.provider.BindBinding(binding).CancelWork(api.RequestIdentity{Key: "restart-" + op, HistoryEpoch: window.HistoryEpoch}); err != nil {
		t.Fatal(err)
	}
	for {
		s := b.successors(op)
		if len(s) == 1 && s[0].State == job.StateCancelled {
			break
		}
		select {
		case <-waitLimit(t).Done():
			t.Fatalf("the new download did not end cancelled: %+v", s)
		case <-time.After(hostTestFilePollInterval):
		}
	}
	b.damage.pass(t.Context(), c)
	b.damage.pass(t.Context(), c)
	if s := b.successors(op); len(s) != 1 {
		t.Fatalf("%d new downloads after a cancel", len(s))
	}
	if told := b.notices(); len(told) != 1 {
		t.Fatalf("told %+v", told)
	}
	if _, err := os.Stat(plain); err != nil {
		t.Fatalf("the damaged file left: %v", err)
	}
	if !strings.Contains(b.said.String(), "cancelled the new download") {
		t.Fatalf("log: %s", b.said.String())
	}
}

// finalOf is where the download op delivered its file.
func (r *refetchBed) finalOf(t *testing.T, op string) string {
	t.Helper()
	store, err := job.NewFileStore(filepath.Join(r.state, "jobs"))
	if err != nil {
		t.Fatal(err)
	}
	rec, err := store.Load(op)
	if err != nil {
		t.Fatal(err)
	}
	spec, err := download.SpecOf(rec)
	if err != nil {
		t.Fatal(err)
	}
	_, final, err := download.LocalSink(store, op, spec.Sink)
	if err != nil {
		t.Fatal(err)
	}
	return final
}

// When OA's file and another app's download are one file, only OA's own
// download starts again, and the other app's download is left to it; with
// only the other app's download, nothing starts.
func TestDamagedModelStartsOnlyOAsOwnDownloadAgain(t *testing.T) {
	b := newRefetchBed(t)
	hold := make(chan struct{})
	t.Cleanup(func() { close(hold) })
	body := bf16Safetensors()
	digest := sha256Digest(body)
	b.download("model.safetensors", body, packTestOperator)
	ours := b.entryOf(digest, 1).Representations[0].Path
	other := `C:\apps\other\other.exe`
	b.download("other.safetensors", body, other)
	var theirs string
	store, err := job.NewFileStore(filepath.Join(b.state, "jobs"))
	if err != nil {
		t.Fatal(err)
	}
	all, err := store.List()
	if err != nil {
		t.Fatal(err)
	}
	for _, rec := range all {
		if program, ok := b.provider.OperationProgram(rec.ID); ok && program == other {
			theirs = b.finalOf(t, rec.ID)
		}
	}
	if theirs == "" {
		t.Fatal("no download of the other app")
	}
	if err := os.Chmod(theirs, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(theirs); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(ours, theirs); err != nil {
		t.Fatal(err)
	}
	b.hold.Store(&hold)
	d := damagedModel{object: digest, size: int64(len(body)), path: theirs, own: true}
	state, _, _, err := b.packing.refetch.fetch(t.Context(), d, "")
	if err != nil || state != refetchRunning {
		t.Fatalf("state %v (%v)", state, err)
	}
	for _, rec := range all {
		if program, _ := b.provider.OperationProgram(rec.ID); program == other && len(b.successors(rec.ID)) != 0 {
			t.Fatal("the other app's download started again")
		}
	}
	if len(b.successors(filepath.Base(ours))) == 0 {
		for len(b.successors(filepath.Base(ours))) == 0 {
			select {
			case <-waitLimit(t).Done():
				t.Fatal("OA's own download did not start again")
			case <-time.After(hostTestFilePollInterval):
			}
		}
	}
	notOurs := &modelRefetch{jobs: filepath.Join(b.state, "jobs"), operator: func(string) bool { return false }}
	notOurs.ready(b.provider.SubmitSuccessor)
	notOurs.programs(b.provider.OperationProgram)
	if state, _, _, err := notOurs.fetch(t.Context(), d, ""); state != refetchNone || err != errRefetchNoRecord {
		t.Fatalf("with no download of OA's own: %v (%v)", state, err)
	}
}

// waitLimits holds each test's wait limit.
var waitLimits sync.Map

// waitLimit ends before the test binary's own limit, so a wait that never
// ends fails with its log in place of a timeout panic.
func waitLimit(t *testing.T) context.Context {
	if ctx, ok := waitLimits.Load(t); ok {
		return ctx.(context.Context)
	}
	ctx := t.Context()
	if deadline, ok := t.Deadline(); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline.Add(-time.Until(deadline)/10))
		t.Cleanup(func() { cancel(); waitLimits.Delete(t) })
	}
	waitLimits.Store(t, ctx)
	return ctx
}
