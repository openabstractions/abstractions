package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	download "github.com/openabstractions/abstraction-download/go"
	request "github.com/openabstractions/abstraction-download/go/abstraction/download/request"
	downloadserve "github.com/openabstractions/abstraction-download/go/serve"
	identity "github.com/openabstractions/abstraction-identity"
	api "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
	"github.com/openabstractions/abstraction-job/go/acceptanceprovider"
	"github.com/openabstractions/abstraction-provider-kit/go/modelplace"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	"github.com/openabstractions/abstraction-storage/go/modelfiles"
	"github.com/openabstractions/abstraction-storage/go/modelpack"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
)

// packTestOperator and packTestApp are the programs that submit the
// fixture downloads: one of OA's own, and another app.
const (
	packTestOperator = `C:\OA\oa.exe`
	packTestApp      = `C:\Apps\other.exe`
)

// mainsIdle reads mains power and idle disks.
type mainsIdle struct{}

func (mainsIdle) OnBattery() (bool, error) { return false, nil }
func (mainsIdle) DiskBusy(context.Context, string, time.Duration) (float64, error) {
	return 0, nil
}

// packBed is a runtime's download service on its own job store with the
// runtime's Proven hook, and the packer it feeds under a private state
// folder, with the machine's readings and rates fixed.
type packBed struct {
	t        *testing.T
	state    string
	provider *acceptanceprovider.Provider
	results  chan packResult
	logs     *lockedLog
	server   *httptest.Server
	files    map[string][]byte
	packing  *runtimePacking
	stop     func()
	// hold, while set, keeps every source request waiting until it closes.
	hold atomic.Pointer[chan struct{}]
}

type packResult struct {
	file   modelpack.IngestFile
	result modelpack.IngestResult
}

type lockedLog struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedLog) logf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	fmt.Fprintf(&l.b, format+"\n", args...)
}

func (l *lockedLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// newPackBed starts the download service with the runtime's hook and, with
// setup applied, the runtime's packing.
func newPackBed(t *testing.T, edit func(*packingSetup)) *packBed {
	t.Helper()
	b := &packBed{t: t, state: t.TempDir(), results: make(chan packResult, 16), logs: &lockedLog{}, files: map[string][]byte{}}
	b.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h := b.hold.Load(); h != nil {
			select {
			case <-*h:
			case <-r.Context().Done():
				return
			}
		}
		body, ok := b.files[strings.TrimPrefix(r.URL.Path, "/")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		http.ServeContent(w, r, "model", time.Unix(1, 0), bytes.NewReader(body))
	}))
	t.Cleanup(b.server.Close)
	packing := newRuntimePacking(b.logs.logf)
	b.packing = packing
	executor := withProvenHook(downloadserve.HTTPExecution{}, packing.proven)
	p, err := acceptanceprovider.OpenWithExecutor(filepath.Join(b.state, "jobs"), "runtime", executor)
	if err != nil {
		t.Fatal(err)
	}
	// The runtime records each name LinkResult makes (runtime.go).
	p.SetResultLinked(packing.resultLinked)
	b.provider = p
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- p.Execute(ctx) }()
	setup := packingSetup{
		state:    b.state,
		free:     func(string) (int64, error) { return 1 << 40, nil },
		operator: func(program string) bool { return program == packTestOperator },
		readings: mainsIdle{},
		rates:    modelpack.Rates{BF16: 15e9, F16: 15e9, Disk: 6.5e9},
		onResult: func(f modelpack.IngestFile, r modelpack.IngestResult) { b.results <- packResult{f, r} },
	}
	// The packing tests pack OA's own downloads, which the runtime does
	// only where a package replaces the plain file.
	packPolicy := modelpack.DefaultPackPolicy()
	packPolicy.ReplacePlain = true
	setup.policy = &packPolicy
	if edit != nil {
		edit(&setup)
	}
	wait := packing.serve(ctx, setup)
	b.stop = sync.OnceFunc(func() {
		cancel()
		<-done
		wait()
	})
	t.Cleanup(b.stop)
	return b
}

// bindingOf is program's local binding on the bed's job service, as a
// caller the receiver proved on this machine.
func (b *packBed) bindingOf(program string) acceptanceprovider.Binding {
	b.t.Helper()
	subject := acceptanceprovider.AuthenticatedSubject{AccountKind: "windows", Account: "S-1-5-21-1-2-3-1001", Executable: program, Program: program}
	scope, err := acceptanceprovider.LocalSubjectScope(subject.AccountKind, subject.Account, program)
	if err != nil {
		b.t.Fatal(err)
	}
	return acceptanceprovider.Binding{Scope: scope, Subject: &subject, Origin: "local", Peer: &identity.Peer{}}
}

// identityOf is the job identity download gave name.
func (b *packBed) identityOf(name, program string) api.RequestIdentity {
	b.t.Helper()
	window, err := b.provider.BindBinding(b.bindingOf(program)).GetHistoryWindow()
	if err != nil {
		b.t.Fatal(err)
	}
	return api.RequestIdentity{Key: name, HistoryEpoch: window.HistoryEpoch}
}

// download runs one download job of body as program and returns the
// result's bytes once it completes.
func (b *packBed) download(name string, body []byte, program string) []byte {
	t := b.t
	t.Helper()
	b.files[name] = body
	binding := b.bindingOf(program)
	window, err := b.provider.BindBinding(binding).GetHistoryWindow()
	if err != nil {
		t.Fatal(err)
	}
	spec := request.Encode(&request.Request{Artifact: request.Artifact{Digest: fmt.Sprintf("sha256:%x", sha256.Sum256(body)), Size: int64(len(body))},
		Sources: []request.Source{{Scheme: "http", Locator: b.server.URL + "/" + name}}})
	id := api.RequestIdentity{Key: name, HistoryEpoch: window.HistoryEpoch}
	v, err := b.provider.BindBinding(binding).Submit(api.Submission{Identity: id, Kind: download.Kind, Spec: spec})
	if err != nil || v.Outcome != api.AcceptanceOutcomeAccepted {
		t.Fatalf("submit %s: %+v %v", name, v, err)
	}
	ops := b.provider.BindOperationsBinding(binding)
	deadline := time.Now().Add(30 * time.Second)
	for {
		o, err := ops.ObserveWork(id)
		if err != nil || o.Snapshot == nil {
			t.Fatalf("observe %s: %+v %v", name, o, err)
		}
		if o.Snapshot.State == api.WorkStateComplete {
			break
		}
		if o.Snapshot.Failure != nil || time.Now().After(deadline) {
			t.Fatalf("download %s: %+v", name, o.Snapshot)
		}
		time.Sleep(20 * time.Millisecond)
	}
	var out []byte
	for {
		r, err := ops.ReadResult(id, int64(len(out)), 65536)
		if err != nil || r.Outcome != api.ResultOutcomeData {
			t.Fatalf("read %s at %d: %+v %v", name, len(out), r, err)
		}
		out = append(out, r.Chunk.Data...)
		if r.Chunk.EOF {
			return out
		}
	}
}

// packed waits for the packer's result for the file of digest.
func (b *packBed) packed(digest string) packResult {
	b.t.Helper()
	timeout := time.After(60 * time.Second)
	for {
		select {
		case r := <-b.results:
			if r.file.Digest == digest {
				return r
			}
		case <-timeout:
			b.t.Fatalf("no pack result for %s; log:\n%s", digest, b.logs)
		}
	}
}

// catalogue opens the runtime's model catalogue and span records.
func (b *packBed) catalogue() (*modelpack.Catalogue, *modelfiles.SpanRecords) {
	b.t.Helper()
	folders := packFolders(b.state)
	c, err := modelpack.OpenCatalogue(modelpack.CatalogueOptions{Context: b.t.Context(), Dir: folders.catalogue, Logf: b.logs.logf})
	if err != nil {
		b.t.Fatal(err)
	}
	recs, err := modelfiles.OpenSpanRecords(folders.spans)
	if err != nil {
		b.t.Fatal(err)
	}
	return c, recs
}

// bf16Safetensors is a safetensors model of BF16 weights shaped like a
// trained layer's, which encode with a gain, and an F32 norm.
func bf16Safetensors() []byte {
	r := rand.New(rand.NewPCG(71, 71^0x9e3779b97f4a7c15))
	weights := make([]byte, 8<<20)
	for i := 0; i < len(weights); i += 2 {
		sd := 0.02
		if r.IntN(64) == 0 {
			sd = 0.3
		}
		bits := math.Float32bits(float32(r.NormFloat64() * sd))
		binary.LittleEndian.PutUint16(weights[i:], uint16((bits+0x7fff+(bits>>16)&1)>>16))
	}
	norm := make([]byte, 4096)
	for i := range norm {
		norm[i] = byte(r.Uint32())
	}
	header := map[string]any{
		"__metadata__": map[string]string{"format": "pt"},
		"layer.weight": map[string]any{"dtype": "BF16", "shape": []int{len(weights) / 2}, "data_offsets": []int{0, len(weights)}},
		"norm":         map[string]any{"dtype": "F32", "shape": []int{len(norm) / 4}, "data_offsets": []int{len(weights), len(weights) + len(norm)}},
	}
	h, _ := json.Marshal(header)
	for len(h)%8 != 0 {
		h = append(h, ' ')
	}
	return slices.Concat(binary.LittleEndian.AppendUint64(nil, uint64(len(h))), h, weights, norm)
}

// q8GGUF is a GGUF v3 model of one Q8_0 tensor and an F32 norm: a
// quantised model with nothing to encode.
func q8GGUF() []byte {
	str := func(b []byte, s string) []byte {
		return append(binary.LittleEndian.AppendUint64(b, uint64(len(s))), s...)
	}
	r := rand.New(rand.NewPCG(80, 81))
	random := func(n int) []byte {
		out := make([]byte, n)
		for i := range out {
			out[i] = byte(r.Uint32())
		}
		return out
	}
	type tensor struct {
		name string
		typ  uint32
		dims []uint64
		data []byte
	}
	tensors := []tensor{{"blk.0.attn_q.weight", 8, []uint64{32, 64}, random(64 * 34)}, {"output_norm.weight", 0, []uint64{256}, random(1024)}}
	b := binary.LittleEndian.AppendUint32([]byte("GGUF"), 3)
	b = binary.LittleEndian.AppendUint64(b, uint64(len(tensors)))
	b = binary.LittleEndian.AppendUint64(b, 2)
	b = str(b, "general.architecture")
	b = binary.LittleEndian.AppendUint32(b, 8)
	b = str(b, "llama")
	b = str(b, "general.alignment")
	b = binary.LittleEndian.AppendUint32(b, 4)
	b = binary.LittleEndian.AppendUint32(b, 32)
	var data []byte
	var offsets []uint64
	for _, t := range tensors {
		for len(data)%32 != 0 {
			data = append(data, 0)
		}
		offsets = append(offsets, uint64(len(data)))
		data = append(data, t.data...)
	}
	for i, t := range tensors {
		b = str(b, t.name)
		b = binary.LittleEndian.AppendUint32(b, uint32(len(t.dims)))
		for _, d := range t.dims {
			b = binary.LittleEndian.AppendUint64(b, d)
		}
		b = binary.LittleEndian.AppendUint32(b, t.typ)
		b = binary.LittleEndian.AppendUint64(b, offsets[i])
	}
	for len(b)%32 != 0 {
		b = append(b, 0)
	}
	return append(b, data...)
}

func sha256Digest(b []byte) string { return fmt.Sprintf("sha256:%x", sha256.Sum256(b)) }

// Rulings 2026-11-22 §2, INF-MP15, INF-MP16, DL-R51: a BF16 model OA's own
// program downloads through the runtime's download service is proven,
// queued and packed in the background, and the runtime's catalogue binds
// one entry to its decoded digest with two representations: the plain
// file and the admitted package. The download's result is the source's
// bytes.
func TestRuntimePackingPacksAProvenBF16Download(t *testing.T) {
	b := newPackBed(t, nil)
	body := bf16Safetensors()
	if got := b.download("model.safetensors", body, packTestOperator); !bytes.Equal(got, body) {
		t.Fatal("the download's result is not the source's bytes")
	}
	digest := sha256Digest(body)
	r := b.packed(digest)
	if r.result.Outcome != modelpack.IngestPacked || r.file.PathReaders {
		t.Fatalf("pack %+v of %+v; log:\n%s", r.result, r.file, b.logs)
	}
	c, _ := b.catalogue()
	e, ok := c.Lookup(digest)
	if !ok || e.Object != digest || len(e.Representations) != 2 || !e.Has(modelpack.KindPlain) || !e.Has(modelpack.KindArchive) {
		t.Fatalf("catalogue entry %+v (%v)", e, ok)
	}
	for _, rep := range e.Representations {
		if rep.Kind == modelpack.KindArchive && (rep.Digest == digest || filepath.Dir(rep.Path) != packFolders(b.state).packages || len(rep.Encodings) == 0) {
			t.Fatalf("archive representation %+v", rep)
		}
		if rep.Kind == modelpack.KindPlain && (rep.Digest != digest || rep.Size != int64(len(body))) {
			t.Fatalf("plain representation %+v", rep)
		}
	}
}

// INF-MP16, INF-MP2: a quantised GGUF ends with one representation, the
// plain file, and OA's span record of it.
func TestRuntimePackingKeepsAProvenGGUFPlain(t *testing.T) {
	b := newPackBed(t, nil)
	body := q8GGUF()
	b.download("model-q8.gguf", body, packTestOperator)
	digest := sha256Digest(body)
	if r := b.packed(digest); r.result.Outcome != modelpack.IngestPlain {
		t.Fatalf("pack %+v; log:\n%s", r.result, b.logs)
	}
	c, recs := b.catalogue()
	e, ok := c.Lookup(digest)
	if !ok || len(e.Representations) != 1 || e.Representations[0].Kind != modelpack.KindPlain {
		t.Fatalf("catalogue entry %+v (%v)", e, ok)
	}
	rec, ok := recs.Lookup(digest)
	if !ok || rec.Length != int64(len(body)) || len(rec.Spans) != 1 {
		t.Fatalf("span record %+v (%v)", rec, ok)
	}
}

// entryOf waits for the runtime's catalogue to hold an entry of digest
// with n representations.
func (b *packBed) entryOf(digest string, n int) modelpack.CatalogueEntry {
	b.t.Helper()
	c, _ := b.catalogue()
	for i := 0; i < 1500; i++ {
		if e, ok := c.Lookup(digest); ok && len(e.Representations) == n {
			return e
		}
		time.Sleep(20 * time.Millisecond)
	}
	b.t.Fatalf("no catalogue entry of %s with %d representations; log: %s", digest, n, b.logs)
	return modelpack.CatalogueEntry{}
}

// Rulings 2026-11-22 §2 "Which copy is kept", INF-MP16: another app's
// download is recorded as read by path without a pin, a hash or a package,
// and the entry stays read by path: OA's own later download of the same
// model is kept plain beside it, and no package is built for it.
func TestRuntimePackingKeepsAnotherAppsModelPlain(t *testing.T) {
	b := newPackBed(t, nil)
	body := bf16Safetensors()
	digest := sha256Digest(body)
	b.download("app.safetensors", body, packTestApp)
	e := b.entryOf(digest, 1)
	if !e.PathReaders || e.Representations[0].Kind != modelpack.KindPlain {
		t.Fatalf("entry %+v", e)
	}
	if _, recs := b.catalogue(); func() bool { _, ok := recs.Lookup(digest); return ok }() {
		t.Fatal("another app's file was hashed for a span record")
	}
	b.download("own.safetensors", body, packTestOperator)
	r := b.packed(digest)
	if r.result.Outcome != modelpack.IngestPlain || !r.file.PathReaders && !strings.Contains(r.result.Why, "path-reading") {
		t.Fatalf("pack %+v of %+v", r.result, r.file)
	}
	if e := b.entryOf(digest, 2); !e.PathReaders || e.Has(modelpack.KindArchive) {
		t.Fatalf("entry %+v", e)
	}
	if entries, _ := os.ReadDir(packFolders(b.state).packages); len(entries) != 0 {
		t.Fatalf("a package was built: %v", entries)
	}
}

// The runtime's pack lease reads the lease book's free memory, and a
// running pack's lease reads lost once nothing is free.
func TestRuntimePackLeaseFollowsTheBook(t *testing.T) {
	var free atomic.Int64
	free.Store(1 << 30)
	l := freeMemoryLease{resource: "memory", free: func(string) (int64, error) { return free.Load(), nil }, every: 10 * time.Millisecond}
	if _, _, err := l.TakeFree(context.Background(), 2<<30, "packing"); !errors.Is(err, modelpack.ErrResourceHeld) {
		t.Fatalf("a pack larger than what is free: %v", err)
	}
	lost, release, err := l.TakeFree(context.Background(), 1<<20, "packing")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	select {
	case <-lost:
		t.Fatal("the lease was lost with memory free")
	case <-time.After(50 * time.Millisecond):
	}
	free.Store(0)
	select {
	case <-lost:
	case <-time.After(5 * time.Second):
		t.Fatal("the lease was not lost once nothing was free")
	}
	release()
}

// Fail open (CLAUDE.md, DL-R51): a packer that cannot open, a lease book
// with no room, and a full queue change nothing about the download: each
// completes with the source's bytes, and the packer writes a log line.
func TestRuntimePackingOffLeavesTheDownloadAlone(t *testing.T) {
	t.Run("packer off", func(t *testing.T) {
		b := newPackBed(t, func(s *packingSetup) { s.state = "" })
		body := bf16Safetensors()
		if got := b.download("model.safetensors", body, packTestOperator); !bytes.Equal(got, body) {
			t.Fatal("the download's result is not the source's bytes")
		}
		if !strings.Contains(b.logs.String(), "model packing is off") {
			t.Fatalf("log:\n%s", b.logs)
		}
	})
	t.Run("no free memory", func(t *testing.T) {
		b := newPackBed(t, func(s *packingSetup) { s.free = func(string) (int64, error) { return 0, nil } })
		body := bf16Safetensors()
		if got := b.download("model.safetensors", body, packTestOperator); !bytes.Equal(got, body) {
			t.Fatal("the download's result is not the source's bytes")
		}
		if r := b.packed(sha256Digest(body)); r.result.Outcome != modelpack.IngestDeferred {
			t.Fatalf("pack %+v", r.result)
		}
	})
	t.Run("queue full", func(t *testing.T) {
		var logs lockedLog
		p := newRuntimePacking(logs.logf)
		start := time.Now()
		for i := range packQueueLength + 10 {
			p.proven(download.ProvenDelivery{Path: fmt.Sprintf(`C:\jobs\%d`, i), Digest: "sha256:" + strings.Repeat("0", 64), Size: 1 << 20})
		}
		if time.Since(start) > time.Second || !strings.Contains(logs.String(), "queue is full") {
			t.Fatalf("a full queue took %v; log:\n%s", time.Since(start), logs.String())
		}
	})
	t.Run("not a model file", func(t *testing.T) {
		dir := t.TempDir()
		for name, body := range map[string][]byte{"zip": []byte("PK\x03\x04 a backend archive, no model"), "short": []byte("GG")} {
			path := filepath.Join(dir, name)
			if err := os.WriteFile(path, body, 0o600); err != nil {
				t.Fatal(err)
			}
			if modelFileHeader(path) {
				t.Fatalf("%s reads as a model file", name)
			}
		}
		for name, body := range map[string][]byte{"gguf": q8GGUF(), "safetensors": bf16Safetensors()} {
			path := filepath.Join(dir, name)
			if err := os.WriteFile(path, body, 0o600); err != nil {
				t.Fatal(err)
			}
			if !modelFileHeader(path) {
				t.Fatalf("%s does not read as a model file", name)
			}
		}
	})
}

// Provider kit INF-MP16, INF-MP17: a provider host loads through the
// runtime's model store at modelplace.ModelStoreIn(state), the folder the
// runtime's packer writes. Its loader fills the packed download from the
// package, proves the fill after the loan, and reports it; the provider's
// catalogue removes nothing. The runtime's settle pass decides: with
// replace_plain off the plain file stays; with replace_plain on and no path
// reader it leaves. A file in a folder another program reads (a store the inventory
// reads for another program, or one of Setup's stores the model host serves
// from), one the model bridge lends, and any file before the inventory was
// read stay; a file in Setup's own store no by-path engine serves leaves.
func TestRuntimeSettlesAProviderProvenFill(t *testing.T) {
	composedWith := func(name, program, root string) storageservice.ComposedInventory {
		return storageservice.ComposedInventory{Stores: []content.Store{{Name: name, Program: program, Locator: root,
			Placement: content.PlacementLocal, Present: true}}}
	}
	viewOf := func(v pathReaderView) func() (pathReaderView, error) {
		return func() (pathReaderView, error) { return v, v.err }
	}
	servedBy := func(store string) func() ([]hostedModel, error) {
		return func() ([]hostedModel, error) { return []hostedModel{{Name: "chat", Store: store, Object: "x"}}, nil }
	}
	for _, c := range []struct {
		name    string
		replace bool
		readers func(t *testing.T, plain string) pathReaders
		removed bool
		// why is a word of the log line that says why the file stays.
		why string
	}{
		{name: "replace_plain off", replace: false},
		{name: "replaced", replace: true, removed: true},
		{name: "another app's store", replace: true, why: "a folder another program reads", readers: func(_ *testing.T, plain string) pathReaders {
			return pathReaders{view: viewOf(pathReaderViewOf(composedWith("lmstudio", "lmstudio", filepath.Dir(plain))))}
		}},
		{name: "Setup's store the model host serves", replace: true, why: "a folder another program reads", readers: func(_ *testing.T, plain string) pathReaders {
			return pathReaders{view: viewOf(pathReaderViewOf(composedWith("oa-catalogue", "", filepath.Dir(plain)))),
				served: servedBy("oa-catalogue")}
		}},
		{name: "Setup's store no engine reads by path", replace: true, removed: true, readers: func(_ *testing.T, plain string) pathReaders {
			return pathReaders{view: viewOf(pathReaderViewOf(composedWith("oa-picture", "", filepath.Dir(plain)))),
				served: servedBy("oa-catalogue")}
		}},
		{name: "Setup's store while the model host's entries are unread", replace: true, readers: func(_ *testing.T, plain string) pathReaders {
			return pathReaders{view: viewOf(pathReaderViewOf(composedWith("oa-picture", "", filepath.Dir(plain)))),
				served: func() ([]hostedModel, error) { return nil, errors.New("unreadable") }}
		}},
		{name: "a junction in another app's store reaches the file", replace: true, why: "resolves to it", readers: func(t *testing.T, plain string) pathReaders {
			store := t.TempDir()
			junction(t, filepath.Join(store, "imported"), filepath.Dir(plain))
			return pathReaders{view: viewOf(pathReaderViewOf(composedWith("lmstudio", "lmstudio", store)))}
		}},
		{name: "a chain of junctions reaches the file", replace: true, why: "resolves to it", readers: func(t *testing.T, plain string) pathReaders {
			store, between := t.TempDir(), t.TempDir()
			junction(t, filepath.Join(between, "onward"), filepath.Dir(plain))
			junction(t, filepath.Join(store, "elsewhere"), between)
			return pathReaders{view: viewOf(pathReaderViewOf(composedWith("lmstudio", "lmstudio", store))), links: &linkCache{}}
		}},
		{name: "a source left out of the composition", replace: true, why: "did not answer", readers: func(_ *testing.T, plain string) pathReaders {
			composed := composedWith("oa-picture", "", filepath.Dir(plain))
			composed.Incomplete = []string{"inventoryd"}
			return pathReaders{view: viewOf(pathReaderViewOf(composed))}
		}},
		{name: "a store with no folder", replace: true, why: "names no folder", readers: func(_ *testing.T, _ string) pathReaders {
			return pathReaders{view: viewOf(pathReaderViewOf(composedWith("ollama", "ollama", "")))}
		}},
		{name: "inventory not read yet", replace: true, readers: func(*testing.T, string) pathReaders {
			return pathReaders{view: (*runtimeProviders)(nil).pathReaderFolders}
		}},
		{name: "lent by the bridge", replace: true, why: "the model bridge lends it", readers: func(_ *testing.T, plain string) pathReaders {
			return pathReaders{view: viewOf(pathReaderView{}), lent: func() ([]string, error) { return []string{plain}, nil }}
		}},
		{name: "lend ledger unreadable", replace: true, readers: func(*testing.T, string) pathReaders {
			return pathReaders{view: viewOf(pathReaderView{}), lent: func() ([]string, error) { return nil, errors.New("not ready") }}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			policy := modelpack.DefaultPackPolicy()
			policy.ReplacePlain = c.replace
			b := newPackBed(t, nil)
			body := bf16Safetensors()
			b.download("model.safetensors", body, packTestOperator)
			digest := sha256Digest(body)
			r := b.packed(digest)
			if r.result.Outcome != modelpack.IngestPacked {
				t.Fatalf("pack %+v; log:\n%s", r.result, b.logs)
			}
			// The bed's runtime settles the catalogue on each proof with no
			// path readers; under load it removed the file before this
			// case's runtime read it. The case's runtime alone settles.
			b.stop()
			loader, err := modelpack.OpenLoader(modelplace.ModelStoreIn(b.state), modelpack.LoaderOptions{Context: t.Context(), Name: "provider", Conditions: mainsCores{}, Logf: b.logs.logf})
			if err != nil {
				t.Fatal(err)
			}
			rep, ok := loader.Package(digest)
			if !ok {
				t.Fatalf("no package; log:\n%s", b.logs)
			}
			s, _, err := loader.Fill(context.Background(), rep, digest, int64(len(body)), nil)
			if err != nil {
				t.Fatal(err)
			}
			loader.Prove(s, rep, nil)
			s.Close()
			loader.Wait()
			if _, err := os.Stat(r.file.Path); err != nil {
				t.Fatalf("the provider removed the plain file: %v", err)
			}
			setup := packingSetup{ctx: t.Context(), state: b.state, policy: &policy}
			if c.readers != nil {
				setup.readers = c.readers(t, r.file.Path)
			}
			_, catalogue, err := newRuntimePacking(b.logs.logf).open(setup)
			if err != nil {
				t.Fatal(err)
			}
			removed, err := catalogue.Settle()
			if err != nil {
				t.Fatal(err)
			}
			_, statErr := os.Stat(r.file.Path)
			if c.removed != (len(removed) == 1) || c.removed != os.IsNotExist(statErr) {
				t.Fatalf("removed %v, plain file %v; log:\n%s", removed, statErr, b.logs)
			}
			if c.why != "" && !strings.Contains(b.logs.String(), c.why) {
				t.Fatalf("no line says %q; log:\n%s", c.why, b.logs)
			}
		})
	}
}

// mainsCores reads mains power and idle cores.
type mainsCores struct{ mainsIdle }

func (mainsCores) CoresBusy(context.Context, time.Duration, time.Duration) (float64, error) {
	return 0, nil
}
