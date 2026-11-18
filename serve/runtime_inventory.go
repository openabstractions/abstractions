package main

import (
	"context"
	"errors"
	"fmt"
	"github.com/openabstractions/abstraction-storage/go/layout"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-identity/go/privatedir"
	"github.com/openabstractions/abstraction-identity/listen"
	router "github.com/openabstractions/abstraction-router/go"
	storage "github.com/openabstractions/abstraction-storage/go"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
	"github.com/openabstractions/abstraction-storage/go/storeconfig"
	watch "github.com/openabstractions/abstraction-watch/go"
)

// inventoryReadAction gates abstraction.storage/inventory@1, the runtime's
// composition of every accepted declared source.
const inventoryReadAction = "abstraction.storage/inventory.read"

// inventorySource is the reader of one ready declared source and the stores
// the runtime accepted for it, or false when this declaration is not one.
func (s *providerSupervisor) inventorySource(ctx context.Context) (storageservice.DesignatedSource, bool) {
	d := s.file.Declaration
	if !slices.Contains(d.Contracts, storageInventorySource) {
		return storageservice.DesignatedSource{}, false
	}
	return s.designatedInventorySource(ctx, s.acceptedInventoryStores())
}

func (s *providerSupervisor) acceptedInventoryStores() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.readiness != wire.DeclarationReadinessReady {
		return nil
	}
	return slices.Clone(s.accepted)
}

func (s *providerSupervisor) designatedInventorySource(ctx context.Context, accepted []string) (storageservice.DesignatedSource, bool) {
	accepted = s.filterSetupInventory(ctx, accepted)
	d := s.file.Declaration
	child := s.childServer.Load()
	if len(accepted) == 0 || s.attachedImageReason(ctx) != "" {
		return storageservice.DesignatedSource{}, false
	}
	var reader storageservice.InventorySourceReader
	if checksAttachedProviderImage(s.file) {
		reader = attachedInventoryReader{ctx: ctx, supervisor: s}
	} else if windowsStartedProvider(d) {
		// Keep an accepted source visible even if its child cannot be proved
		// for a page. Its read must report unavailable, not an empty store.
		transport := childInventoryTransport{supervisor: s, child: child}
		if child != nil {
			client := listen.FrameClient{Endpoint: s.endpoint, Timeout: s.p.timing.inventoryBudget, MaxFrame: 8 << 20,
				Server: &listen.ServerExpectation{Principal: s.p.principal, Program: d.Program, Process: &child.process}}
			transport.exchange = client.WithContext(ctx).ExchangeFrameTimed
		}
		reader = content.NewInventorySourceClient(transport)
	} else {
		transport, err := s.transport(ctx, s.p.timing.inventoryBudget)
		if err != nil {
			s.p.report(err)
			return storageservice.DesignatedSource{}, false
		}
		reader = content.NewInventorySourceClient(transport)
	}
	stores := make([]string, 0, len(accepted))
	for _, resource := range accepted {
		stores = append(stores, strings.TrimPrefix(resource, "store:"))
	}
	return storageservice.DesignatedSource{Program: d.Program, Stores: stores, Reader: reader}, true
}

// A composition keeps its original child even when it asks for another page.
// The provider fence can refuse a retired owner, but never chooses a successor.
type childInventoryTransport struct {
	supervisor *providerSupervisor
	child      *providerChildServer
	exchange   func([]byte, func(int64) ([]byte, error)) ([]byte, error)
}

func (t childInventoryTransport) ExchangeFrame(frame []byte) ([]byte, error) {
	return t.ExchangeFrameTimed(frame, nil)
}

func (t childInventoryTransport) ExchangeFrameTimed(frame []byte, timed func(int64) ([]byte, error)) ([]byte, error) {
	if t.child == nil || t.child != t.supervisor.liveServerChild() || !t.currentOwner(true) {
		return nil, listen.ErrServerUntrusted
	}
	reply, err := t.exchange(frame, timed)
	if err != nil {
		return nil, err
	}
	// A complete, already authenticated reply survives child exit. A retired
	// registration owner still cannot contribute to the current composition.
	if !t.currentOwner(false) {
		return nil, listen.ErrServerUntrusted
	}
	return reply, nil
}

func (t childInventoryTransport) currentOwner(requireOpen bool) bool {
	s := t.supervisor
	p := s.p
	name := s.file.Declaration.Name
	p.mu.Lock()
	defer p.mu.Unlock()
	return (!requireOpen || !p.closingLocked()) && p.retiring[name] == nil && p.supervisors[name] == s
}

// Every inventory exchange takes its own image hold. A source retained by
// a composition cannot return a page after its registration was superseded.
type attachedInventoryReader struct {
	ctx        context.Context
	supervisor *providerSupervisor
}

func (r attachedInventoryReader) Snapshot(continuation string, limit int64) (content.SourcePage, error) {
	return r.read(func(client *content.InventorySourceClient) (content.SourcePage, error) {
		return client.Snapshot(continuation, limit)
	})
}

func (r attachedInventoryReader) Verify(target string) (content.SourcePage, error) {
	return r.read(func(client *content.InventorySourceClient) (content.SourcePage, error) {
		return client.Verify(target)
	})
}

func (r attachedInventoryReader) Recheck(digest, target string) (content.SourcePage, error) {
	return r.read(func(client *content.InventorySourceClient) (content.SourcePage, error) {
		return client.Recheck(digest, target)
	})
}

func (r attachedInventoryReader) read(call func(*content.InventorySourceClient) (content.SourcePage, error)) (content.SourcePage, error) {
	return r.readContext(r.ctx, r.supervisor.p.timing.inventoryBudget, call)
}

func (r attachedInventoryReader) readContext(parent context.Context, budget time.Duration, call func(*content.InventorySourceClient) (content.SourcePage, error)) (content.SourcePage, error) {
	ctx, cancel := context.WithTimeout(parent, budget)
	defer cancel()
	return r.readHeld(ctx, func() (content.SourcePage, error) {
		transport, err := r.supervisor.transport(ctx, budget)
		if err != nil {
			return content.SourcePage{}, err
		}
		return call(content.NewInventorySourceClient(transport))
	})
}

func (r attachedInventoryReader) readHeld(ctx context.Context, call func() (content.SourcePage, error)) (content.SourcePage, error) {
	s := r.supervisor
	proof, why := s.openAttachedImage(ctx)
	if why != "" {
		return content.SourcePage{}, errors.New(why)
	}
	defer proof.image.Close()
	page, err := call()
	if err != nil {
		return content.SourcePage{}, err
	}
	if why := s.checkHeldProviderImage(ctx, proof, true, nil); why != "" {
		return content.SourcePage{}, errors.New(why)
	}
	return page, nil
}

// heldRefresh is how often the runtime re-reads what the machine holds. A
// store changes when a person downloads a model in another app; the model
// host's allowlist follows on this clock (models_discovered.go), so a model
// added there reaches the apps within it. A walk reads listings and cached
// headers, and hashes nothing.
const heldRefresh = 30 * time.Second

// inventoryProvenance keeps the router's model catalogue told what the
// storage inventory says this machine holds. It reads the same composition
// the runtime serves, and writes only router provenance.
type inventoryProvenance struct {
	providers *runtimeProviders
	router    *router.Router
	report    func(error)
	wake      chan struct{}
	// reads counts refreshes: started and finished, and done is closed and
	// replaced each time one finishes (readNow).
	readsMu       sync.Mutex
	readsStarted  uint64
	readsFinished uint64
	// changedFunc is changed as a value for hooks of other parts.
	changedFunc func()
	// readsAsked is the refresh a start or a change asked for.
	readsAsked uint64
	readsDone  chan struct{}
	// pending asks the next demand survey for a refresh: a source or
	// package folder had no watch coverage at the last read.
	pending atomic.Bool
	// lifecycle guards registration of the single producer and its stop.
	lifecycle sync.Mutex
	stopped   bool
	cancel    context.CancelFunc
	done      chan struct{}
	// begun is closed when the producer starts or the provenance stops,
	// whichever comes first.
	begun chan struct{}
	// busy reports whether program holds resource with a verified lease (a
	// loaded engine); nil reports nothing busy.
	busy func(program, resource string) bool
	// held is what the router was last told; a store whose source did not
	// answer keeps its part of it.
	held []router.HeldObject
	// missed counts, per store, the refreshes in a row it went unread
	// (boundUnread).
	missed map[string]int
	// Sources on the last completed composition that did not answer.
	unansweredSources []string
	// installed reads the file-backed stores (provider_installed.go).
	installed installedStores
	// packing owns OA's admitted packages; nil holds none.
	packing *runtimePacking
	rights  *inferenceRightsRecovery
	borrow  *runtimeBorrow
}

// alsoHeld is what the runtime's own stores hold beside the inventory's:
// the file-backed stores' files and OA's model store's packages.
func (p *inventoryProvenance) alsoHeld(ctx context.Context, stores []string) []router.HeldObject {
	report := func(err error) {
		if ctx.Err() == nil && p.report != nil {
			p.report(err)
		}
	}
	held := p.installed.current(ctx, stores, report, p.changed)
	return append(held, p.packing.packagesHeld()...)
}

func newInventoryProvenance(providers *runtimeProviders, r *router.Router, report func(error)) *inventoryProvenance {
	if providers == nil || r == nil {
		return nil
	}
	p := &inventoryProvenance{providers: providers, router: r, report: report, wake: make(chan struct{}, 1), readsDone: make(chan struct{}), begun: make(chan struct{})}
	p.changedFunc = p.changed
	r.SetHeldDemand(func() {
		if p.pending.Swap(false) {
			p.changed()
		}
	})
	r.SetHeldRead(p.readNow)
	if providers.disabledPath != "" {
		p.installed.cache = filepath.Join(filepath.Dir(providers.disabledPath), installedHashesFile)
	}
	return p
}

// changed asks for one refresh; it never blocks a caller of notify.
func (p *inventoryProvenance) changed() {
	if p == nil {
		return
	}
	p.asked()
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

// readNow asks for a refresh and waits until one that started after the
// ask has told the router what the stores hold, or ctx ends. A model a
// person just put in a store's folder is then in a fresh catalogue read,
// whether or not a watch saw the folder appear.
func (p *inventoryProvenance) readNow(ctx context.Context) {
	p.readsMu.Lock()
	target := p.readsStarted + 1
	p.readsMu.Unlock()
	p.changed()
	for {
		p.readsMu.Lock()
		finished, done := p.readsFinished, p.readsDone
		p.readsMu.Unlock()
		if finished >= target {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-done:
		}
	}
}

// asked records that the next refresh to start covers an ask made now.
func (p *inventoryProvenance) asked() {
	p.readsMu.Lock()
	p.readsAsked = p.readsStarted + 1
	p.readsMu.Unlock()
}

// awaitRunning waits until every refresh started or asked for before the
// call has told the router what the stores hold. A call before the producer
// starts waits for its first refresh. When ctx ends first, or the
// provenance stopped before it started, the list could not be read and the
// error says so. A store with no watch coverage at the last refresh is read
// now; a watched store is read only when its watch reports a change.
func (p *inventoryProvenance) awaitRunning(ctx context.Context) error {
	if p == nil {
		return nil
	}
	if p.pending.Swap(false) {
		p.changed()
	}
	if p.begun != nil {
		select {
		case <-p.begun:
		case <-ctx.Done():
			return fmt.Errorf("model list: the first store reading of this start has not finished: %w", ctx.Err())
		}
	}
	p.readsMu.Lock()
	target := max(p.readsStarted, p.readsAsked)
	p.readsMu.Unlock()
	p.lifecycle.Lock()
	running := p.done
	p.lifecycle.Unlock()
	if running == nil {
		return errors.New("model list: the store reading stopped before it started")
	}
	for {
		p.readsMu.Lock()
		finished, done := p.readsFinished, p.readsDone
		p.readsMu.Unlock()
		if finished >= target {
			return nil
		}
		select {
		case <-running:
			return nil
		case <-ctx.Done():
			return fmt.Errorf("model list: the store reading has not finished: %w", ctx.Err())
		case <-done:
		}
	}
}

// readStarted and readFinished bracket one refresh for readNow.
func (p *inventoryProvenance) readStarted() uint64 {
	p.readsMu.Lock()
	defer p.readsMu.Unlock()
	p.readsStarted++
	return p.readsStarted
}

func (p *inventoryProvenance) readFinished(n uint64) {
	p.readsMu.Lock()
	defer p.readsMu.Unlock()
	p.readsFinished = max(p.readsFinished, n)
	close(p.readsDone)
	p.readsDone = make(chan struct{})
}

// start runs the single producer until stop or ctx ends.
func (p *inventoryProvenance) start(ctx context.Context) {
	if p == nil {
		return
	}
	p.lifecycle.Lock()
	defer p.lifecycle.Unlock()
	if p.stopped || p.done != nil || ctx.Err() != nil {
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	p.cancel, p.done = cancel, done
	p.asked()
	if p.begun != nil {
		close(p.begun)
	}
	go func() {
		defer close(done)
		p.run(ctx)
	}()
}

// stop refuses later starts and joins a running producer.
func (p *inventoryProvenance) stop() {
	if p == nil {
		return
	}
	p.lifecycle.Lock()
	if !p.stopped && p.done == nil && p.begun != nil {
		close(p.begun)
	}
	p.stopped = true
	cancel, done := p.cancel, p.done
	p.lifecycle.Unlock()
	if done != nil {
		cancel()
		<-done
	}
}

// run refreshes on change events. Legacy sources and failed watches refresh
// on the next demand survey (pending); nothing here runs on a timer.
func (p *inventoryProvenance) run(ctx context.Context) {
	if p == nil {
		return
	}
	lostFollows := make(map[*providerSupervisor]inventoryGeneration)
	var packageWatches [2]*watch.DirSource
	packageDirs := p.packing.packageRecordDirs()
	digests := digestRecordWatch{report: p.report}
	if p.providers != nil && p.providers.packagesByPath {
		digests.getenv = p.providers.childGetenv
	}
	defer func() {
		for _, source := range packageWatches {
			if source != nil {
				_ = source.Close()
			}
		}
		digests.close()
		// A file-backed store reading may be saving its digest cache.
		p.installed.wait()
	}()
	for ctx.Err() == nil {
		// A startup notification that already arrived is covered by this
		// read. A notification after this point schedules a fresh pass.
		select {
		case <-p.wake:
		default:
		}
		rightsEpoch, rightsChanged, rightsRetry := p.rights.policyWatch()
		readiness := p.providers.inventoryGeneration()
		packageChanges, packageRetry := armInventoryPackageWatches(packageDirs, &packageWatches)
		digestChanges := digests.arm(p.borrow != nil)
		follows := newAttachedInventoryFollow(ctx)
		observation := p.providers.observeInventory(follows.ctx, rightsRetry)
		observation.generation.readiness, observation.generation.rights = readiness, rightsEpoch
		binding := observation.generation
		follows.start(&observation, lostFollows)
		read := p.readStarted()
		p.refresh(follows.ctx, observation)
		p.readFinished(read)
		if p.borrow != nil {
			p.borrow.finishRefresh(observation.generation)
		}
		if len(observation.native) != 0 && len(p.unansweredSources) != 0 {
			// A live invalidation channel cannot repair a failed listing
			// by itself. Retain the existing checked recovery path.
			observation.retry = true
		}
		// A source or package folder with no watch coverage is read again on
		// the next demand survey, never on a timer.
		p.pending.Store(observation.retry || packageRetry)
		select {
		case <-ctx.Done():
		case <-p.wake:
		case <-observation.generation.readiness:
		case <-observation.generation.registry:
		case <-rightsChanged:
		case <-follows.changed:
			if follows.lost != nil && binding.current() {
				lostFollows[follows.lost] = binding
			}
		case _, open := <-packageChanges[0]:
			if !open {
				_ = packageWatches[0].Close()
				packageWatches[0] = nil
			}
		case _, open := <-packageChanges[1]:
			if !open {
				_ = packageWatches[1].Close()
				packageWatches[1] = nil
			}
		case _, open := <-digestChanges:
			if !open {
				digests.close()
			}
		}
		follows.close()
	}
}

// Arm each directory independently: a native source for one package
// directory does not prove that the other one is covered.
func armInventoryPackageWatches(dirs [2]string, sources *[2]*watch.DirSource) ([2]<-chan struct{}, bool) {
	var changes [2]<-chan struct{}
	retry := false
	for i, dir := range dirs {
		if dir == "" {
			continue
		}
		if sources[i] == nil {
			source, err := watch.NewDirSource([]string{dir}, nil, watch.DefaultEvery)
			if err != nil {
				retry = true
				continue
			}
			if source.Mechanism() == watch.Polled {
				_ = source.Close()
				retry = true
				continue
			}
			sources[i] = source
		}
		changes[i] = sources[i].Changes()
	}
	return changes, retry
}

// digestRecordWatch follows the inventory's digest record
// (source.Env.DigestRecordPath), whose folder inventoryd makes at start: a
// digest it records wakes a refresh, whose borrow observation writes that
// model's borrow rule.
type digestRecordWatch struct {
	source *watch.DirSource
	report func(error)
	// reported keeps one line per run for a watch that cannot start.
	reported bool
	// getenv, on engine check's runtime alone, reads the account folders
	// of the inventoryd that runtime starts, which keeps the record there;
	// nil reads this process's own.
	getenv func(string) string
}

func (w *digestRecordWatch) note(err error) {
	if w.report != nil && !w.reported {
		w.reported = true
		w.report(err)
	}
}

// digestRecordSettle is how long the record stays still before a refresh.
const digestRecordSettle = 100 * time.Millisecond

func (w *digestRecordWatch) arm(wanted bool) <-chan struct{} {
	if !wanted {
		return nil
	}
	if w.source != nil {
		return w.source.Changes()
	}
	getenv := os.Getenv
	if w.getenv != nil {
		getenv = w.getenv
	}
	goos := runtime.GOOS
	home, _ := layout.EnvironmentHome(goos, getenv)
	record := storeconfig.DigestRecordPath(goos, home, getenv)
	// The record's private folder is made here when inventoryd has not
	// made it yet, so the first digest it records wakes a refresh.
	if err := privatedir.Ensure(filepath.Dir(record)); err != nil {
		w.note(fmt.Errorf("runtime Borrow: the digest record folder cannot be made; a hashed model is borrowed after the next store change: %w", err))
		return nil
	}
	source, err := watch.NewDirSource([]string{filepath.Dir(record)}, []string{record}, digestRecordSettle)
	if err != nil {
		w.note(fmt.Errorf("runtime Borrow: the digest record cannot be watched; a hashed model is borrowed after the next store change: %w", err))
		return nil
	}
	if source.Mechanism() == watch.Polled {
		_ = source.Close()
		w.note(errors.New("runtime Borrow: the digest record has no change notification; a hashed model is borrowed after the next store change"))
		return nil
	}
	w.source = source
	return source.Changes()
}

func (w *digestRecordWatch) close() {
	if w.source != nil {
		_ = w.source.Close()
	}
	w.source = nil
}

type inventoryObservation struct {
	sources    []storageservice.DesignatedSource
	native     []attachedInventoryReader
	fileStores []string
	complete   bool
	retry      bool
	generation inventoryGeneration
}

type inventoryGeneration struct {
	readiness, registry, rights, native <-chan struct{}
}

func (g inventoryGeneration) current() bool {
	select {
	case <-g.readiness:
		return false
	case <-g.registry:
		return false
	case <-g.rights:
		return false
	case <-g.native:
		return false
	default:
		return true
	}
}

// observeInventory uses one Registry discovery for source eligibility,
// permitted file-backed stores and the path view's completeness.
func (p *runtimeProviders) observeInventory(ctx context.Context, rightsRetry bool) inventoryObservation {
	var observation inventoryObservation
	var evidence providerReadEvidence
	supervisors := p.sortedSupervisorsObserved(ctx, false, &evidence)
	observation.generation.registry = evidence.inventoryRegistry
	observation.fileStores = p.fileBackedStores(ctx, supervisors)
	observation.retry = evidence.incomplete || len(observation.fileStores) != 0
	rightsUnwatched := false
	declared, complete := 0, 0
	for _, s := range supervisors {
		d := s.file.Declaration
		if s.file.Disabled {
			continue
		}
		if rightsRetry && len(d.resources("store")) != 0 {
			rightsUnwatched = true
			observation.retry = true
		}
		if !slices.Contains(d.Contracts, storageInventorySource) {
			continue
		}
		declared++
		accepted := s.acceptedInventoryStores()
		if p.decide != nil {
			accepted = slices.DeleteFunc(accepted, func(resource string) bool {
				return !p.decide(ctx, d.Program, ActionInventoryProvide, resource)
			})
		}
		if source, ok := s.designatedInventorySource(ctx, accepted); ok {
			observation.sources = append(observation.sources, source)
			if reader, attached := source.Reader.(attachedInventoryReader); attached && !rightsRetry && p.decide != nil && s.inventoryObserveNative() {
				observation.native = append(observation.native, reader)
			} else {
				observation.retry = true
			}
			if inventoryStoresComplete(d, source.Stores) {
				complete++
			}
		} else if len(accepted) != 0 {
			// A permitted source that could not be opened needs the
			// existing recovery path.
			observation.retry = true
		}
	}
	observation.complete = !evidence.incomplete && !rightsUnwatched && declared > 0 && declared == complete
	return observation
}

func (p *inventoryProvenance) observeSourceAnswers(sources []storageservice.DesignatedSource, incomplete []string) {
	for _, source := range sources {
		if slices.Contains(p.unansweredSources, source.Program) && !slices.Contains(incomplete, source.Program) {
			// An answered redial is a recovery event. It does not
			// authenticate any host declaration for the binding owner.
			p.providers.hostBindings.requestSourceRecovery()
			break
		}
	}
	p.unansweredSources = slices.Clone(incomplete)
}

// refresh reads every accepted source once and tells the router what the
// stores hold. A composition that refuses leaves the last answer in place:
// the router's provenance says what was last read, never that a store went
// empty because a source was busy.
func (p *inventoryProvenance) refresh(ctx context.Context, observation inventoryObservation) {
	if ctx.Err() != nil || !observation.generation.current() {
		return
	}
	sources := observation.sources
	if len(sources) == 0 {
		p.providers.notePathUnread(errors.New("no inventory source is read"))
		p.held = nil
		if p.borrow != nil {
			p.borrow.models.Store(nil)
		}
		also := p.alsoHeld(ctx, observation.fileStores)
		p.router.SetHeld(also)
		// What the runtime's own stores hold, a finished download among
		// them, still makes a package's offer a hosted model.
		if wrote, err := p.providers.addHeldOffers(ctx, also, p.busy); err != nil && ctx.Err() == nil && p.report != nil {
			p.report(fmt.Errorf("runtime model host: %w", err))
		} else if wrote != "" && p.report != nil {
			p.report(fmt.Errorf("runtime model host: the inventory changed the hosted models: %s", wrote))
		}
		return
	}
	call, cancel := context.WithTimeout(ctx, p.providers.timing.inventoryBudget)
	defer cancel()
	composed, err := storageservice.Compose(call, sources)
	if ctx.Err() != nil || !observation.generation.current() {
		return
	}
	if err != nil {
		if p.borrow != nil {
			p.borrow.models.Store(nil)
		}
		p.providers.notePathUnread(fmt.Errorf("the inventory did not compose: %w", err))
		if ctx.Err() == nil {
			// With no answered source, Compose returns no partial result.
			// Retain the exact source names for the next checked redial.
			p.unansweredSources = make([]string, len(sources))
			for i, source := range sources {
				p.unansweredSources[i] = source.Program
			}
			if p.report != nil {
				p.report(fmt.Errorf("runtime inventory: %w", err))
			}
		}
		return
	}
	if ctx.Err() == nil {
		p.observeSourceAnswers(sources, composed.Incomplete)
	}
	catalogue := codeCatalogue(ctx, p.providers)
	hosted, hostedErr := p.providers.catalogueHosted()
	var verification []catalogueVerifyTarget
	if hostedErr == nil {
		verification = catalogueVerifyTargets(composed, hosted, catalogue)
		composed = catalogueInventory(composed, hosted, catalogue)
	} else if p.report != nil {
		p.report(fmt.Errorf("runtime catalogue hosting: %w", hostedErr))
	}
	if ctx.Err() != nil || !observation.generation.current() {
		return
	}
	if p.missed == nil {
		p.missed = map[string]int{}
	}
	held, current, gone := boundUnread(p.missed, p.held, composed)
	if ctx.Err() == nil && p.report != nil {
		if len(composed.Incomplete) > 0 {
			p.report(fmt.Errorf("runtime inventory: %s did not answer in time; their stores keep what was last read", strings.Join(composed.Incomplete, ", ")))
		}
		if len(gone) > 0 {
			p.report(fmt.Errorf("runtime inventory: %s went unread for %d refreshes and count as empty until read again", strings.Join(gone, ", "), missedLimit))
		}
	}
	p.held = held
	if p.borrow != nil {
		if err := p.borrow.observe(call, current, sources, observation.generation); err != nil && ctx.Err() == nil && p.report != nil {
			p.report(fmt.Errorf("runtime Borrow permissions: %w", err))
		}
	}
	// The view reads this composition as it came: a store not read now
	// leaves the view unable to answer.
	p.providers.notePathFolders(composed, observation.complete, observation.generation)
	also := p.alsoHeld(ctx, observation.fileStores)
	p.router.SetHeld(append(slices.Clone(held), also...))
	if pictureStoreReadIn(current) && p.providers.pictureStoreRead.CompareAndSwap(false, true) {
		// The router's hosts are built again with the offer recipes,
		// now that the store's holdings are what the router was told.
		p.providers.notify("picture store read")
	}
	wrote, err := p.providers.reconcileModelHostHolding(ctx, current, also, p.busy)
	if err != nil && ctx.Err() == nil && p.report != nil {
		p.report(fmt.Errorf("runtime model host: %w", err))
	} else if wrote != "" && p.report != nil {
		p.report(fmt.Errorf("runtime model host: the inventory changed the hosted models: %s", wrote))
	}
	if err := verifyCatalogueModels(call, sources, verification); err != nil && ctx.Err() == nil && p.report != nil {
		p.report(fmt.Errorf("runtime catalogue verification: %w", err))
	}
}

// missedLimit is how many refreshes in a row a store may go unread before
// the runtime counts it as empty: 10 refreshes of heldRefresh (30 s) is five
// minutes. That is long enough for a slow walk of a large store (a mapped
// or network Hugging Face cache of tens of GB) to finish inside inventoryd,
// which keeps walking and answers with the result once it has it, and short
// enough that a hung drive or a removed app's store stops being offered to
// apps within minutes.
const missedLimit = 10

// unreadReason is why this composition did not read a store now: its source
// did not answer, or answered from an earlier observation
// (storage.UnansweredSourceError, storage.StaleObservationError); "" for a
// store it read.
func unreadReason(s content.Store) string {
	for _, e := range s.Errors {
		switch {
		case e.Detail == storage.UnansweredSourceError:
			return "unanswered"
		case strings.HasPrefix(e.Detail, storage.StaleObservationError):
			return "stale"
		}
	}
	return ""
}

// boundUnread applies one composition to the counts of refreshes each store
// went unread (missed, updated in place) and answers what the router is told,
// what the model host's reconciler reads, and the stores past missedLimit.
//
//   - A store its source read now resets its count.
//   - A store not read now keeps what was last known of it: an unanswered
//     one what the router was last told (last), a stale one the earlier
//     observation its source answered with. Its errors make the reconciler
//     keep its entries and add none.
//   - A store not read for missedLimit refreshes counts as read and empty:
//     the router is told nothing of it and the reconciler drops its entries,
//     until its source reads it again.
func boundUnread(missed map[string]int, last []router.HeldObject, composed storageservice.ComposedInventory) ([]router.HeldObject, storageservice.ComposedInventory, []string) {
	reasons := map[string]string{}
	for _, s := range composed.Stores {
		if r := unreadReason(s); r != "" {
			reasons[s.Name] = r
		}
	}
	for name := range missed {
		if reasons[name] == "" {
			delete(missed, name)
		}
	}
	gone := map[string]bool{}
	var goneNames []string
	for name := range reasons {
		missed[name]++
		if missed[name] >= missedLimit {
			gone[name] = true
			goneNames = append(goneNames, name)
		}
	}
	slices.Sort(goneNames)
	current := composed
	if len(gone) > 0 {
		current = storageservice.ComposedInventory{Incomplete: composed.Incomplete}
		for _, s := range composed.Stores {
			if gone[s.Name] {
				s.Errors = nil
			}
			current.Stores = append(current.Stores, s)
		}
		for _, m := range composed.Manifests {
			if !gone[m.Manifest.Store] {
				current.Manifests = append(current.Manifests, m)
			}
		}
		for _, o := range composed.Objects {
			if !gone[o.Store] {
				current.Objects = append(current.Objects, o)
			}
		}
		current.Dangling = composed.Dangling
	}
	held := heldObjects(current)
	for _, o := range last {
		if reasons[o.Store] == "unanswered" && !gone[o.Store] {
			held = append(held, o)
		}
	}
	return held, current, goneNames
}

// modelDescriptor is the manifest kind whose descriptor says what weights are.
const modelDescriptor = "abstraction.model/descriptor@1"

// heldObjects is what the router matches host models against: each manifest
// under the names its store gives it, the model descriptor its store published
// for it, and each stray object under the digest its store published. Nothing
// is hashed and no path is exposed.
func heldObjects(composed storageservice.ComposedInventory) []router.HeldObject {
	out := make([]router.HeldObject, 0, len(composed.Manifests)+len(composed.Objects))
	for _, m := range composed.Manifests {
		held := router.HeldObject{Store: m.Manifest.Store, Manifest: m.Manifest.ID, EntryCount: len(m.Manifest.Entries)}
		if m.Manifest.Kind == modelDescriptor {
			held.Descriptor = m.Manifest.Descriptor
		}
		for _, name := range m.Manifest.Names {
			held.Names = append(held.Names, name.Name)
		}
		for index, e := range m.Manifest.Entries {
			entry := held
			entry.Entry, entry.EntryRole, entry.Size = index, e.Role, e.Size
			entry.Evidence = e.Evidence
			if len(m.Manifest.Entries) == 1 {
				entry.Object = m.Manifest.ID
			}
			if e.Evidence != content.EvidenceNone && e.Digest != "" {
				entry.Digest = e.Digest
			}
			out = append(out, entry)
		}
		if len(m.Manifest.Entries) == 0 && len(held.Names) > 0 {
			out = append(out, held)
		}
	}
	for _, o := range composed.Objects {
		if o.Object.Evidence == content.EvidenceNone || o.Object.Digest == "" {
			continue
		}
		out = append(out, router.HeldObject{Store: o.Store, Digest: o.Object.Digest, Evidence: o.Object.Evidence, Size: o.Object.Size})
	}
	return out
}

// inventorySources is every accepted declared source, in declaration order.
// A declaration the runtime has not accepted a store for is not a source.
func (p *runtimeProviders) inventorySources(ctx context.Context) []storageservice.DesignatedSource {
	if p == nil {
		return nil
	}
	var out []storageservice.DesignatedSource
	for _, s := range p.sorted() {
		if source, ok := s.inventorySource(ctx); ok {
			out = append(out, source)
		}
	}
	return out
}

// servedInventorySources is inventorySources for a read an application
// made, and answers at once. Each supervisor is read once: a source still
// starting or restarting is listed with a reader that waits for it on its
// first read, and a ready source is listed as inventorySources lists it. A
// source that is stopped, failed or missing is never waited for. A damage
// report reaches only the ready sources: the waiting reader takes no
// recheck.
func (p *runtimeProviders) servedInventorySources(ctx context.Context) []storageservice.DesignatedSource {
	if p == nil {
		return nil
	}
	var out []storageservice.DesignatedSource
	for _, s := range p.sorted() {
		if source, ok := s.pendingInventorySource(ctx); ok {
			out = append(out, source)
		} else if source, ok := s.inventorySource(ctx); ok {
			out = append(out, source)
		}
	}
	return out
}

// pendingInventorySource is s as a source whose read is still coming, when
// s declares inventory-source@1 and is starting or restarting. It lists the
// declared stores that pass the checks acceptStores makes without the
// source's description: eligible for any reservation and permitted by
// inventory.provide. A store declared and permitted that the source does not
// describe once it is ready reads as not answered, and the composition
// answers unavailable for it.
func (s *providerSupervisor) pendingInventorySource(ctx context.Context) (storageservice.DesignatedSource, bool) {
	d := s.file.Declaration
	if !slices.Contains(d.Contracts, storageInventorySource) || !s.inventoryPending() {
		return storageservice.DesignatedSource{}, false
	}
	var stores []string
	for _, store := range d.resources("store") {
		if slices.Contains(stores, store) || reservedStore(store) && !s.isSetupInventorySource(store) {
			continue
		}
		if s.p.decide != nil && s.p.decide(ctx, d.Program, ActionInventoryProvide, ResourceStore(store)) {
			stores = append(stores, store)
		}
	}
	if len(stores) == 0 {
		return storageservice.DesignatedSource{}, false
	}
	return storageservice.DesignatedSource{Program: d.Program, Stores: stores,
		Reader: &startingInventoryReader{ctx: ctx, providers: s.p, name: d.Name, seen: s}}, true
}

// startingInventoryReader is a source still starting, found by its
// declaration's name. Its first read waits for the providers' next change
// until the supervisor holding that name is no longer starting, and keeps
// what the source is then for every later page. A declaration replaced
// meanwhile is followed under its name, and is waited for while it starts or
// awaits a start it can make; one that cannot start reads as a new read
// would read it; a name no supervisor holds is a
// source removed, which holds nothing.
type startingInventoryReader struct {
	ctx       context.Context
	providers *runtimeProviders
	name      string
	// seen is the supervisor the read found starting.
	seen     *providerSupervisor
	mu       sync.Mutex
	resolved bool
	source   storageservice.DesignatedSource
	present  bool
}

func (r *startingInventoryReader) resolve() (storageservice.DesignatedSource, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.resolved {
		return r.source, r.present, nil
	}
	for {
		changed := r.providers.inventoryGeneration()
		s := r.providers.supervisorNamed(r.name)
		if s == nil {
			break
		}
		if !s.inventoryPending() && (s == r.seen || !s.awaitsStart()) {
			r.source, r.present = s.inventorySource(r.ctx)
			break
		}
		select {
		case <-changed:
		case <-r.ctx.Done():
			return storageservice.DesignatedSource{}, false, r.ctx.Err()
		}
	}
	r.resolved = true
	return r.source, r.present, nil
}

func (r *startingInventoryReader) Snapshot(continuation string, limit int64) (content.SourcePage, error) {
	source, present, err := r.resolve()
	if err != nil {
		return content.SourcePage{}, err
	}
	if !present {
		return emptySourcePage(), nil
	}
	page, err := source.Reader.Snapshot(continuation, limit)
	return acceptedSourcePage(page, source.Stores), err
}

func (r *startingInventoryReader) Verify(target string) (content.SourcePage, error) {
	source, present, err := r.resolve()
	if err != nil {
		return content.SourcePage{}, err
	}
	if !present {
		return emptySourcePage(), nil
	}
	page, err := source.Reader.Verify(target)
	return acceptedSourcePage(page, source.Stores), err
}

// emptySourcePage is the complete page of a source that holds nothing.
func emptySourcePage() content.SourcePage {
	return content.SourcePage{Outcome: content.SourcePageOutcomePage, Stores: []content.Store{}, Manifests: []content.ManifestHolders{},
		Objects: []content.ObjectHolders{}, Dangling: []content.Dangling{}, Changes: []content.SourceChange{}, Complete: true}
}

// acceptedSourcePage keeps the stores, manifests and objects of page that
// belong to the accepted stores.
func acceptedSourcePage(page content.SourcePage, accepted []string) content.SourcePage {
	page.Stores = slices.DeleteFunc(slices.Clone(page.Stores), func(s content.Store) bool { return !slices.Contains(accepted, s.Name) })
	page.Manifests = slices.DeleteFunc(slices.Clone(page.Manifests), func(m content.ManifestHolders) bool { return !slices.Contains(accepted, m.Manifest.Store) })
	page.Objects = slices.DeleteFunc(slices.Clone(page.Objects), func(o content.ObjectHolders) bool { return !slices.Contains(accepted, o.Store) })
	return page
}

// supervisorNamed is the supervisor that holds name now, staged or in
// service, or nil when no declaration holds it.
func (p *runtimeProviders) supervisorNamed(name string) *providerSupervisor {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.supervisors[name]
}
