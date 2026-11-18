package main

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"

	"io"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	download "github.com/openabstractions/abstraction-download/go"
	"github.com/openabstractions/abstraction-download/go/archive"
	downloadserve "github.com/openabstractions/abstraction-download/go/serve"
	"github.com/openabstractions/abstraction-job/go/acceptanceprovider"
	"github.com/openabstractions/abstraction-provider-kit/go/modelplace"
	router "github.com/openabstractions/abstraction-router/go"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	"github.com/openabstractions/abstraction-storage/go/modelfiles"
	"github.com/openabstractions/abstraction-storage/go/modelpack"
)

// Pack on ingest, wired (rulings 2026-11-22 §2, "Store and catalogue";
// provider kit INF-MP15, INF-MP16; download DL-R51). The download service
// tells the runtime of every file it proves against a SHA-256 and delivers,
// on a bounded queue that never blocks the download. A file whose first
// bytes are a safetensors or GGUF header goes to OA's model packer, which
// packs it in the background or keeps it plain with its span record, and
// records its representations in the runtime's model catalogue. A packer that is off, failing or full changes
// nothing about the download and writes a log line.

// packQueueLength bounds the proven files waiting for the packer; a file
// that finds the queue full stays plain, unrecorded, with one log line.
const packQueueLength = 256

// runtimePacking is the runtime's side of pack on ingest: the download
// service's Proven hook and the packer it feeds.
type runtimePacking struct {
	// refetch downloads OA's own damaged models again; the job host hands
	// it its successor submission once it listens.
	refetch *modelRefetch
	// links is the catalogue's reading of the links in other programs'
	// folders; each removal pass starts it afresh.
	links *linkCache
	// published keeps the folders applications publish as model_folders
	// for one pass, as links keeps the links.
	published *folderCache
	queue     chan download.ProvenDelivery
	// held asks the model catalogue to read what the store holds again.
	held atomic.Pointer[func()]
	// named carries each name LinkResult gave a result to the packer's
	// goroutine, which records it in the catalogue (INF-MP16, "Names of
	// one file"); recorded wakes it after each pack result.
	named      chan string
	recorded   chan struct{}
	settleWake chan struct{}
	readerPass chan struct{}
	logf       func(string, ...any)
	full       atomic.Int64
	// store is the catalogue and admissions once the packer opened, which
	// the inventory's refresh lists to the router (packagesHeld).
	store atomic.Pointer[packageStore]
	// recipes is every digest a recipe names, which the Storage page does
	// not offer for cleanup; nil names none.
	recipes func(context.Context) (map[string]bool, bool)
}

// packageStore is the runtime's open model store.
type packageStore struct {
	catalogue  *modelpack.Catalogue
	admissions *modelpack.Admissions
	folders    runtimePackFolders
}

// packageRecordDirs are the private folders opened by this packer. Both
// catalogue entries (including FillProven commits) and admissions affect
// which packages the router can list.
func (p *runtimePacking) packageRecordDirs() [2]string {
	if p != nil {
		if s := p.store.Load(); s != nil {
			return [2]string{s.folders.catalogue, s.folders.admissions}
		}
	}
	return [2]string{}
}

func newRuntimePacking(logf func(string, ...any)) *runtimePacking {
	return &runtimePacking{refetch: &modelRefetch{}, queue: make(chan download.ProvenDelivery, packQueueLength),
		named: make(chan string, packQueueLength), recorded: make(chan struct{}, 1), settleWake: make(chan struct{}, 1),
		readerPass: make(chan struct{}, 1), logf: logf}
}

// resultLinked is the job service's hook for each name LinkResult made
// (JOB-A17). It returns at once: a name that finds the queue full stays
// unrecorded, and its file keeps every name.
func (p *runtimePacking) resultLinked(l acceptanceprovider.ResultLinked) {
	if p == nil || !filepath.IsAbs(l.Destination) {
		return
	}
	select {
	case p.named <- l.Destination:
	default:
		p.logf("runtime: model packing: the queue is full; %s is not recorded, and its file keeps its names", l.Destination)
	}
}

// resultHeld is the job service's question before it collects a linked
// result: the catalogue holds the file at path as a plain file of a model,
// under that name or another. A catalogue not yet open, or one that cannot
// be read, holds every result.
func (p *runtimePacking) resultHeld(path string) bool {
	if p == nil {
		return false
	}
	s := p.store.Load()
	if s == nil || s.catalogue == nil {
		return true
	}
	entries, err := s.catalogue.Entries()
	if err != nil {
		return true
	}
	file, err := os.Stat(path)
	if err != nil {
		return false
	}
	for _, e := range entries {
		for _, r := range e.Representations {
			if r.Kind != modelpack.KindPlain {
				continue
			}
			if held, err := os.Stat(r.Path); err == nil && os.SameFile(held, file) {
				return true
			}
		}
	}
	return false
}

// maxUnrecordedNames bounds the linked names waiting for their file's pack
// to record it; the oldest leaves first and keeps its file whole.
const maxUnrecordedNames = packQueueLength

// proven is the download service's Proven hook. It returns at once: a
// file that finds the queue full is logged and left. The job store names a
// result by its operation, so the queue's reader tells a model file by its
// first bytes.
func (p *runtimePacking) proven(d download.ProvenDelivery) {
	if p == nil || d.Size < minModelFile {
		return
	}
	select {
	case p.queue <- d:
	default:
		if p.full.Add(1) == 1 {
			p.logf("runtime: model packing: the queue is full; %s stays plain", d.Path)
		}
	}
}

// minModelFile is the smallest file the queue takes: a model file holds at
// least a header and one tensor.
const minModelFile = 64

// maxSafetensorsHeader bounds the header length a safetensors file may
// declare, as the provider kit's reader does.
const maxSafetensorsHeader = 100 << 20

// modelFileHeader reports a file whose first bytes are a GGUF header or a
// safetensors header length followed by its JSON. A file it cannot read is
// none, and so is anything other than a regular file, which an open could
// wait on (a FIFO outside Windows).
func modelFileHeader(path string) bool {
	if st, err := os.Lstat(path); err != nil || !st.Mode().IsRegular() {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	var head [9]byte
	if _, err := io.ReadFull(f, head[:]); err != nil {
		return false
	}
	if string(head[:4]) == "GGUF" {
		return true
	}
	n := binary.LittleEndian.Uint64(head[:8])
	return n >= 2 && n <= maxSafetensorsHeader && head[8] == '{'
}

// withProvenHook gives the native download executors the Proven hook. A
// delegated (NAS) executor proves its files on the NAS and is returned as
// it is.
func withProvenHook(executor acceptanceprovider.Executor, hook func(download.ProvenDelivery)) acceptanceprovider.Executor {
	switch e := executor.(type) {
	case downloadserve.HTTPExecution:
		e.Proven = hook
		return e
	case downloadserve.LegacySinkExecution:
		e.Proven = hook
		return e
	}
	return executor
}

// withOwnRequests gives the native download executors the predicates for
// measured source order and confirmed model members (DL-R56 and DL-R61).
func withOwnRequests(executor acceptanceprovider.Executor, own func(account, program string) bool, modelMember func(context.Context, string, download.Artifact) (download.ModelArchiveMember, error)) acceptanceprovider.Executor {
	switch e := executor.(type) {
	case downloadserve.HTTPExecution:
		e.OwnRequest = own
		e.ClassifyModelMember = modelMember
		return e
	case downloadserve.LegacySinkExecution:
		e.OwnRequest = own
		e.ClassifyModelMember = modelMember
		return e
	}
	return executor
}

// ownRequests names OA's own programs once the runtime's rights are
// composed: an operator program in the runtime's own account. Before then it
// names none.
type ownRequests struct{ rights atomic.Pointer[runtimeRights] }

func (o *ownRequests) is(account, program string) bool {
	r := o.rights.Load()
	return r != nil && account == r.owner && r.isOperator(program)
}

// packingSetup is what the runtime gives its packer: the state folder its
// records live under, what the lease book could grant without a yield, who
// counts as one of OA's own programs, the disk floor check, and the
// readings, lease and policy a test injects (nil reads the machine).
type packingSetup struct {
	state string
	// ctx is the packer's lifetime; a catalogue write held by another
	// program waits within it. serve sets it.
	ctx context.Context
	// damage tells each damaged model once; nil tells nothing.
	damage *modelDamage
	// jobs is the runtime's job store, whose results are OA's own names of
	// its downloads; "" is the one under state.
	jobs       string
	free       func(resource string) (int64, error)
	operator   func(program string) bool
	checkSpace func(dir string, n int64) error
	readings   modelpack.PackConditions
	lease      modelpack.PackLease
	policy     *modelpack.PackPolicy
	rates      modelpack.Rates
	onResult   func(modelpack.IngestFile, modelpack.IngestResult)
	// readers are the other programs' path reads the catalogue checks
	// before it removes a plain file (runtime_pathreaders.go).
	readers       pathReaders
	readerEvents  func() catalogueReaderEvents
	readPublished func(context.Context) ([]string, error)
}

// runtimePackFolders are the model store under the runtime's state and the
// packer's folders in it.
type runtimePackFolders struct{ store, spans, admissions, catalogue, packages string }

// The provider hosts load through the same store (provider kit INF-MP17,
// modelplace.DefaultModelStore).
func packFolders(state string) runtimePackFolders {
	store := modelplace.ModelStoreIn(state)
	f := modelpack.Folders(store)
	return runtimePackFolders{store: store, spans: f.Spans, admissions: f.Admissions, catalogue: f.Catalogue, packages: f.Packages}
}

// serve opens the packer under s.state and runs it until ctx ends; the
// returned function waits for it. A packer that cannot open is logged, and
// the queue is then drained so no proven file waits on it.
func (p *runtimePacking) serve(ctx context.Context, s packingSetup) (wait func()) {
	var wg sync.WaitGroup
	s.ctx = ctx
	packer, catalogue, err := p.open(s)
	if err != nil {
		p.logf("runtime: model packing is off: %v", err)
	}
	var waiting []string
	if s.damage != nil && p.refetch != nil {
		p.refetch.jobs, p.refetch.checkSpace, p.refetch.operator = s.jobs, s.checkSpace, s.operator
		if p.refetch.jobs == "" && s.state != "" {
			p.refetch.jobs = modelplace.JobStoreIn(s.state)
		}
		s.damage.refetch = p.refetch.fetch
		if records, err := modelfiles.OpenSpanRecords(packFolders(s.state).spans); err == nil {
			s.damage.records = records
		} else {
			p.logf("runtime: model damage: the span records could not be opened; no damaged file is replaced: %v", err)
		}
	}
	// A pass runs after the start, when a new download of a damaged model is
	// recorded, and after a settle that changed the damage the catalogue
	// records, a new damage; its own writes start no pass. A name a loader
	// held when a pass ran is replaced at the next of these.
	damagePass := func() {
		if s.damage != nil && catalogue != nil {
			s.damage.pass(ctx, catalogue)
			p.heldChanged()
		}
	}
	damageChanged := func() {
		if s.damage != nil && catalogue != nil && s.damage.passOnChange(ctx, catalogue) {
			p.heldChanged()
		}
	}
	wg.Go(func() {
		// The start's pass runs behind the start: a loader chooses no
		// damaged file meanwhile, and nothing in the start reads its result.
		damagePass()
		for {
			select {
			case <-ctx.Done():
				return
			case name := <-p.named:
				if catalogue == nil || !modelFileHeader(name) {
					continue
				}
				if !p.recordName(catalogue, name) {
					// The file's pack has not recorded it yet: the name is
					// tried again after each pack result.
					if len(waiting) == maxUnrecordedNames {
						p.logf("runtime: model packing: %s is not recorded; its file keeps its names", waiting[0])
						waiting = waiting[1:]
					}
					waiting = append(waiting, name)
				}
				p.catalogueChanged()
			case <-p.recorded:
				if catalogue == nil {
					continue
				}
				waiting = slices.DeleteFunc(waiting, func(name string) bool { return p.recordName(catalogue, name) })
				p.catalogueChanged()
			case d := <-p.queue:
				if catalogue == nil || !modelFileHeader(d.Path) {
					continue
				}
				if !s.ownDownload(d) {
					// Another app reads its own download by path: the file is
					// recorded as it is, with no pin, hash or package.
					if err := catalogue.RecordPathRead(d.Path, d.Digest, d.Size); err != nil {
						p.logf("runtime: model packing: %s of another app is not recorded: %v", d.Path, err)
					}
					p.heldChanged()
					continue
				}
				// OA's own download is listed and loads from its plain file
				// from now. A pack would leave the model on disk twice
				// unless its package replaces the plain file, so it runs
				// only where the policy replaces plain files.
				if err := catalogue.RecordPlain(d.Path, d.Digest, d.Size); err != nil {
					p.logf("runtime: model packing: %s is not recorded: %v", d.Path, err)
				} else if catalogue.Damaged(d.Digest) {
					// A new download of a damaged model replaces its file.
					damagePass()
				}
				p.heldChanged()
				if packer != nil && s.packPolicy().ReplacePlain {
					packer.Proven(modelpack.IngestFile{Path: d.Path, Digest: d.Digest})
				}
			}
		}
	})
	if packer != nil {
		wg.Go(func() { packer.Run(ctx) })
		wg.Go(func() {
			settleCatalogue(ctx, catalogue, catalogueSettleSources{
				dirs: p.packageRecordDirs(), wake: p.settleWake, readers: s.readerEvents,
				retryAfter: s.settleEvery(), afterPass: damageChanged,
			}, p.logf, func() func() {
				release, _ := p.prepareCatalogueReaders(ctx)
				return release
			})
		})
	}
	return wg.Wait
}

// recordName records name as another name of the plain file the catalogue
// holds there, and reports whether the name is settled: recorded, gone or
// refused. A file no entry holds yet is not settled.
func (p *runtimePacking) recordName(catalogue *modelpack.Catalogue, name string) bool {
	objects, err := catalogue.RecordName(name)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return true
	case err != nil:
		p.logf("runtime: model packing: %s is not recorded, and its file keeps its names: %v", name, err)
		return true
	}
	for _, object := range objects {
		p.logf("runtime: model packing: %s is another name of %s", name, object)
	}
	return len(objects) > 0
}

// packed is the packer's result hook: the waiting names are tried again
// and the model catalogue reads the store's packages.
func (p *runtimePacking) packed() {
	p.heldChanged()
	select {
	case p.recorded <- struct{}{}:
	default:
	}
}

func (p *runtimePacking) heldChanged() {
	if f := p.held.Load(); f != nil {
		(*f)()
	}
}

// packagesHeld is each object OA's model store holds for a loader now, as
// an admitted package or as its plain file, as the router's held objects: the store
// oa-models with the object's digest, which the admission proved by
// hashing (INF-MP16, "Listing"). A model whose only copy is a package stays
// listed. Before the packer opens it holds none.
func (p *runtimePacking) packagesHeld() []router.HeldObject {
	if p == nil {
		return nil
	}
	s := p.store.Load()
	if s == nil {
		return nil
	}
	objects, err := s.catalogue.Held(s.admissions)
	if err != nil {
		p.logf("runtime: model packing: the model store's packages could not be listed: %v", err)
	}
	held := make([]router.HeldObject, 0, len(objects))
	for _, object := range objects {
		held = append(held, router.HeldObject{Store: packageStoreName, Digest: object, Evidence: content.EvidenceHashed})
	}
	return held
}

// packageStoreName is the store the router names for OA's model store.
const packageStoreName = "oa-models"

// packPolicy is the setup's pack policy, the shipped one by default.
func (s packingSetup) packPolicy() modelpack.PackPolicy {
	if s.policy != nil {
		return *s.policy
	}
	return modelpack.DefaultPackPolicy()
}

// settleEvery is the fallback interval when an event cannot cover a
// pending settlement or an opened record directory.
func (s packingSetup) settleEvery() time.Duration {
	policy := modelpack.DefaultPackPolicy()
	if s.policy != nil {
		policy = *s.policy
	}
	return time.Duration(policy.RetryAfterMS) * time.Millisecond
}

// open makes the packer and its catalogue in the runtime's state.
func (p *runtimePacking) open(s packingSetup) (*modelpack.Packer, *modelpack.Catalogue, error) {
	if s.state == "" || !filepath.IsAbs(s.state) {
		return nil, nil, errors.New("the runtime has no private state folder")
	}
	folders := packFolders(s.state)
	records, err := modelfiles.OpenSpanRecords(folders.spans)
	if err != nil {
		return nil, nil, err
	}
	admissions, err := modelpack.OpenAdmissions(folders.admissions)
	if err != nil {
		return nil, nil, err
	}
	// A plain file of an entry no app reads by path is one of OA's own
	// downloads; at removal it still counts as read while it lies in a
	// folder another program reads, including the model_folders a live
	// application publishes, and while the model bridge lends it
	// (runtime_pathreaders.go).
	readers := s.readers
	readers.logf = p.logf
	readers.jobs = s.jobs
	if readers.jobs == "" {
		readers.jobs = modelplace.JobStoreIn(s.state)
	}
	p.links = &linkCache{}
	readers.links = p.links
	p.published = nil
	readPublished := s.readPublished
	if readers.published != nil {
		readPublished = func(context.Context) ([]string, error) { return s.readers.published() }
	}
	if readPublished != nil {
		p.published = &folderCache{read: readPublished}
		readers.published = p.published.get
	}
	catalogue, err := modelpack.OpenCatalogue(modelpack.CatalogueOptions{Dir: folders.catalogue, Policy: s.policy,
		PathReaders: readers.reads, Admissions: admissions, Logf: p.logf, Context: s.ctx})
	if err != nil {
		return nil, nil, err
	}
	lease := s.lease
	if lease == nil {
		resource := modelpack.DefaultPackPolicy().LeaseResource
		if s.policy != nil {
			resource = s.policy.LeaseResource
		}
		policy := modelpack.DefaultPackPolicy()
		if s.policy != nil {
			policy = *s.policy
		}
		lease = freeMemoryLease{resource: resource, free: s.free, every: time.Duration(policy.WatchEveryMS) * time.Millisecond}
	}
	onResult := func(f modelpack.IngestFile, r modelpack.IngestResult) {
		p.packed()
		if s.onResult != nil {
			s.onResult(f, r)
		}
	}
	packer, err := modelpack.NewPacker(modelpack.PackerOptions{Records: records, Admissions: admissions, Catalogue: catalogue, Dir: folders.packages,
		Lease: lease, Readings: s.readings, Policy: s.policy, Rates: s.rates, CheckSpace: s.checkSpace, Logf: p.logf, OnResult: onResult})
	// A packer that cannot start leaves the catalogue open: proven
	// downloads are still recorded and listed as plain files.
	p.store.Store(&packageStore{catalogue: catalogue, admissions: admissions, folders: folders})
	if err != nil {
		return nil, catalogue, err
	}
	return packer, catalogue, nil
}

// ownDownload reports a proven file one of OA's own programs submitted. A
// download another app submitted, or one whose app is unknown, lands where
// that app reads it by path (rulings 2026-11-22 §2, "Which copy is kept").
func (s packingSetup) ownDownload(d download.ProvenDelivery) bool {
	return d.App != "" && s.operator != nil && s.operator(d.App)
}

// freeMemoryLease is the runtime's pack lease: the pack starts only while
// its working set fits what the runtime's lease book could grant without a
// yield (Book.Free, RES-L6), and holds no lease of its own. While the pack
// runs the book is read again at each tick of every; once nothing is free
// the lease reads lost and the pack stops between batches and waits. A
// book that cannot answer reads held.
type freeMemoryLease struct {
	resource string
	free     func(resource string) (int64, error)
	every    time.Duration
}

func (l freeMemoryLease) TakeFree(ctx context.Context, amount int64, _ string) (<-chan struct{}, func(), error) {
	if l.free == nil {
		return nil, nil, fmt.Errorf("%w: the runtime has no lease book", modelpack.ErrResourceHeld)
	}
	resource := l.resource
	free, err := l.free(resource)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %s: %v", modelpack.ErrResourceHeld, resource, err)
	}
	if free < amount {
		return nil, nil, fmt.Errorf("%w: %s has %d bytes free, the pack needs %d", modelpack.ErrResourceHeld, resource, free, amount)
	}
	every := min(max(l.every, 10*time.Millisecond), 10*time.Second)
	lost, stop, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ctx.Done():
				return
			case <-t.C:
				// The pack's own working set counts in the book's measured
				// use, so it stops only once nothing at all is free.
				if free, err := l.free(resource); err == nil && free <= 0 {
					close(lost)
					return
				}
			}
		}
	}()
	var once sync.Once
	return lost, func() { once.Do(func() { close(stop); <-done }) }, nil
}

// packingLog writes one runtime diagnostic per packer message; each says
// what the packer could not do.
func packingLog(format string, args ...any) {
	runtimeDiagnostic(logstore.LevelWarn, fmt.Sprintf(format, args...))
}

// runtimePackingSetup is the packer's setup in a running runtime: its state
// folder, the lease book composed with inference, the operator programs
// rights names, the local download floor (DL-R45) for the package folder's
// volume, and the folders the applications of apps publish as model_folders,
// read within the current removal pass.
func runtimePackingSetup(options runtimeFlags, inference *runtimeInference, rights *runtimeRights, apps *applicationV3Gateway, questions *runtimeAsks) packingSetup {
	s := packingSetup{checkSpace: checkLocalDownloadSpace, jobs: options.jobRoot}
	if state, err := credentialsState(options); err == nil {
		s.state = state
		s.damage = &modelDamage{told: damageNotes(state), notify: questions.askNotifier(), logf: packingLog}
		removeOldDamageNotes(packFolders(state).store, packingLog)
	}
	// Before the inventory is read, and without one, every plain file
	// counts as read.
	s.readers.view = (*runtimeProviders)(nil).pathReaderFolders
	s.readers.queued = archive.QueuedSources
	s.readPublished = func(call context.Context) ([]string, error) {
		return applicationModelFolders(call, apps, packingLog)()
	}
	var providers *runtimeProviders
	if inference != nil && inference.providers != nil {
		providers = inference.providers
		s.readers.view = providers.pathReaderFolders
		s.readers.served = providers.catalogueHosted
		s.readers.lent = func() ([]string, error) { return providers.lentLinks(context.Background()) }
	}
	s.readerEvents = func() catalogueReaderEvents { return observeCatalogueReaders(providers, apps) }
	if inference != nil && inference.resources != nil && inference.resources.book != nil {
		book := inference.resources.book
		s.free = func(resource string) (int64, error) { return book.Free(resource, true) }
	}
	if rights != nil {
		s.operator = rights.isOperator
	}
	return s
}
