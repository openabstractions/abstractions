package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	rights "github.com/openabstractions/abstraction-rights/go"
	router "github.com/openabstractions/abstraction-router/go"
)

type hostBindingDeclaration struct {
	binding  string
	declarer string
	product  bool
	serving  bool
	damaged  bool
}

type hostBindingView map[string]hostBindingDeclaration

type hostBindingPublication struct {
	legacyHeld           bool
	stamp                hostSourceStamp
	held                 bool
	view                 hostBindingView
	pending              int
	reason               string
	pendingDone          chan struct{}
	adopting             bool
	adopted              bool
	rightsPending        bool
	refreshAfterAdoption bool
	write                hostBindingWrite
}

type hostBindingRetry struct {
	pending   <-chan struct{}
	displaced bool
}

type hostBindingWrite struct {
	sequence     uint64
	owner        *hostAuthorityEdit
	replacements map[string]hostBindingReplacement
}

type hostBindingReplacement struct{ from, to string }

type hostAuthorityEdit struct {
	bindings *runtimeHostBindings
	name     string
	active   atomic.Bool
}

type runtimeHostBindings struct {
	rights       *runtimeRights
	router       *router.Router
	routerFailed atomic.Bool
	current      atomic.Pointer[hostBindingPublication]

	startedView    chan struct{}
	startupSignal  sync.Once
	startupStopped atomic.Bool
	startedRights  chan struct{}
	rightsSignal   sync.Once
	// startupRead closes once startup's first host read and adoption
	// attempt has ended, published or handed to the background owner.
	startupRead     chan struct{}
	startupReadOnce sync.Once

	recovery      chan struct{}
	recoveryMu    sync.Mutex
	retrying      atomic.Bool
	retryStart    time.Time
	attempts      int
	retrySignal   chan struct{}
	healing       bool
	healPublished bool
	healQueued    bool

	connectMu     sync.RWMutex
	connects      atomic.Pointer[pendingConnects]
	damageEpoch   atomic.Uint64
	publicationMu sync.Mutex
	published     chan struct{}
	// stateMu guards state, closed at each change of current.
	stateMu sync.Mutex
	state   chan struct{}

	mu             sync.Mutex
	started        bool
	firstView      bool
	startupContext context.Context
	startupRetry   bool
	startupNext    hostBindingRetry
	adopted        bool
	previous       hostBindingView
	removed        map[string]bool
	publishedWrite uint64
	carriedWrite   map[string]uint64

	// standing holds, per host name, the binding move of a committed
	// standing carry (standingKeepCarries) until a publication rebinds it.
	standingMu sync.Mutex
	standing   map[string]hostBindingReplacement

	// The provider mutex guards edit reservations. Rights never takes it.
	removals map[string]*hostRemoval
}

type hostRemoval struct {
	providers *runtimeProviders
	old       providerFile
	committed bool // confirmed registry mutation, even when projection fails
	capture   *hostPermitRemovals
	report    func() error
}

func (p *runtimeProviders) newHostRemoval() *hostRemoval {
	if p == nil || p.hostBindings == nil {
		return nil
	}
	return &hostRemoval{providers: p}
}

func (p *runtimeProviders) hostRemovalPendingLocked(name string) bool {
	return p != nil && p.hostBindings != nil && p.hostBindings.removals[name] != nil
}

func (p *runtimeProviders) hostFacetsAvailableLocked(spec registration.RegistrationSpec) bool {
	if p == nil || p.hostBindings == nil || len(p.hostBindings.removals) == 0 {
		return true
	}
	for _, facet := range registrationReferences(spec) {
		if p.hostRemovalPendingLocked(facet.Name) {
			return false
		}
	}
	return true
}

func (p *runtimeProviders) admitsHostRemovalOwnerLocked(name string, retirement *hostRemoval) bool {
	var owner *hostRemoval
	if p != nil && p.hostBindings != nil {
		owner = p.hostBindings.removals[name]
	}
	if retirement != nil && retirement.old.Declaration.Name != "" {
		return retirement.old.Declaration.Name == name && owner == retirement
	}
	return owner == nil
}

func (r *hostRemoval) reserveLocked(old providerFile) bool {
	if r == nil || !hostRightsDeclaration(old) {
		return true
	}
	name := old.Declaration.Name
	owners := r.providers.hostBindings
	if owners.removals[name] != nil {
		return false
	}
	if owners.removals == nil {
		owners.removals = make(map[string]*hostRemoval)
	}
	r.old = old
	owners.removals[name] = r
	return true
}

// retire runs with neither registry owner locked. The outer edit fence has
// already stopped runtime-written Allows, even inside their own CAS. A carry
// that already started must release its owner before we retire the binding.
func (r *hostRemoval) retire(ctx context.Context) error {
	if r == nil || r.old.Declaration.Name == "" {
		return nil
	}
	b := r.providers.hostBindings
	if !b.mu.TryLock() {
		return errors.New("host permissions: reconcile in progress")
	}
	b.mu.Unlock()
	// The locked Rights edit checks the saved profile. The removal can
	// repair a collision that prevents publication of the routing view.
	rightsCtx, report := b.rights.policy.DeferOnChange(ctx)
	r.report = report
	var err error
	r.capture, err = b.rights.retireHostPermits(rightsCtx, r.old.Declaration.Name, r.old.bindingID())
	return err
}

func (r *hostRemoval) matches(file providerFile) bool {
	if r == nil || r.old.Declaration.Name == "" {
		return true
	}
	selected := file.servingFile()
	return selected.Declaration.Name == r.old.Declaration.Name && selected.bindingID() == r.old.bindingID() &&
		selected.RegistrationKey == r.old.RegistrationKey && selected.Source == r.old.Source && selected.Disabled == r.old.Disabled
}

func (r *hostRemoval) confirm() {
	if r == nil || !r.committed || r.capture == nil {
		return
	}
	b := r.providers.hostBindings
	b.mu.Lock()
	if b.removed == nil {
		b.removed = make(map[string]bool)
	}
	b.removed[r.old.Declaration.Name] = true
	b.mu.Unlock()
}

// finish runs after the edit fence has reconciled the resulting view, so
// settlement can read the successor and the Activity row proves removal.
func (r *hostRemoval) finish() {
	if r == nil || r.old.Declaration.Name == "" {
		return
	}
	p := r.providers
	p.mu.Lock()
	delete(p.hostBindings.removals, r.old.Declaration.Name)
	p.mu.Unlock()
	if r.report != nil {
		if err := r.report(); err != nil {
			p.report(err)
		}
	}
	if r.committed && r.capture != nil {
		p.hostBindings.rights.recordRetiredHostPermits(r.capture, p.report)
	}
}

// currentHostBinding is called even inside a Rights edit. A checked empty
// view says the name has no serving host. A missing view reports uncertainty.
func (b *runtimeHostBindings) currentHostBinding(name string) (string, bool) {
	publication := b.current.Load()
	if !publication.hostRightsReady() {
		return "", false
	}
	host := publication.view[name]
	if host.damaged {
		return "", false
	}
	if !host.serving {
		return "", !publication.held
	}
	return host.binding, true
}

func (b *runtimeHostBindings) hostDamaged(name string) bool {
	p := b.current.Load()
	return p != nil && p.view[name].damaged
}

// During legacy migration every saved Allow waits for a complete read.
// A known damaged declaration has no imminent recovery event.
func (b *runtimeHostBindings) damagePending(name string) bool {
	p := b.current.Load()
	return p != nil && (p.view[name].damaged || p.legacyHeld)
}

func (p *hostBindingPublication) hostRightsReady() bool {
	return p != nil && p.view != nil && !p.rightsPending
}

// swapCurrent replaces the publication and wakes every stateChanged waiter:
// each start and end of an edit, adoption or refresh, good or bad.
func (b *runtimeHostBindings) swapCurrent(prior, next *hostBindingPublication) bool {
	if !b.current.CompareAndSwap(prior, next) {
		return false
	}
	b.signalState()
	return true
}

// signalState wakes every stateChanged waiter.
func (b *runtimeHostBindings) signalState() {
	b.stateMu.Lock()
	if b.state != nil {
		close(b.state)
		b.state = nil
	}
	b.stateMu.Unlock()
}

// stateChanged closes at the next change of the publication. A waiter takes
// it before reading the publication.
func (b *runtimeHostBindings) stateChanged() <-chan struct{} {
	b.stateMu.Lock()
	defer b.stateMu.Unlock()
	if b.state == nil {
		b.state = make(chan struct{})
	}
	return b.state
}

// awaitSettled waits until a host view is published and no refresh, edit or
// startup adoption of it is running, or ctx ends. A view held for a damaged
// declaration counts as published: its healthy hosts serve. With no view and
// nothing running it starts the recovery refresh itself; one that ends
// without a view is the error.
func (b *runtimeHostBindings) awaitSettled(ctx context.Context) error {
	if b == nil {
		return nil
	}
	requested := false
	for {
		changed := b.stateChanged()
		current := b.current.Load()
		if current != nil && current.view != nil && !current.adopting && current.pending == 0 {
			return nil
		}
		b.recoveryMu.Lock()
		recovering := b.healQueued || b.healing
		b.recoveryMu.Unlock()
		running := current != nil && (current.adopting || current.pending != 0)
		if !running && !recovering {
			why := "the host refresh published no view"
			if current != nil && current.reason != "" {
				why = current.reason
			}
			if requested || b.recovery == nil {
				return fmt.Errorf("model list: %s", why)
			}
			b.requestRecovery()
			requested = true
			continue
		}
		select {
		case <-changed:
		case <-ctx.Done():
			why := "host view not published"
			if current != nil && current.reason != "" {
				why = current.reason
			}
			return fmt.Errorf("model list: host recovery did not finish (%s): %w", why, ctx.Err())
		}
	}
}

// hostBindingChanged gives a waiter the publication following its decision.
// It must take this channel before reading Rights. A failed read or a fence
// alone cannot wake a waiter into treating an unchecked view as current.
func (b *runtimeHostBindings) hostBindingChanged() <-chan struct{} {
	if b == nil {
		return nil
	}
	b.publicationMu.Lock()
	defer b.publicationMu.Unlock()
	if b.published == nil {
		b.published = make(chan struct{})
	}
	return b.published
}

func (b *runtimeHostBindings) hostBindingPublished() {
	// The recovery survey can outlive its publication. Demand from a
	// subsequent held view needs a successor even while that survey runs.
	b.recoveryMu.Lock()
	b.healPublished = true
	b.recoveryMu.Unlock()

	b.publicationMu.Lock()
	defer b.publicationMu.Unlock()
	if b.published != nil {
		close(b.published)
		b.published = nil
	}
}

// requestRecovery merges arrivals and source events with the same in-flight
// checked refresh. A failed refresh never schedules its own successor.
func (b *runtimeHostBindings) requestRecovery() {
	b.queueRecovery(false, false)
}

func (b *runtimeHostBindings) requestSourceRecovery() {
	b.queueRecovery(true, false)
}

// A checked Rights-file event can recover a Registry view already published in
// degraded mode. A Router survey alone cannot trigger that same retry.
func (b *runtimeHostBindings) requestRightsRecovery() {
	b.queueRecovery(true, true)
}

func (b *runtimeHostBindings) queueRecovery(sourceEvent, rightsEvent bool) {
	if b == nil || b.recovery == nil {
		return
	}
	if current := b.current.Load(); current != nil && current.view != nil && !current.held && !b.retrying.Load() && (!rightsEvent || !current.rightsPending) {
		return
	}
	b.recoveryMu.Lock()
	defer b.recoveryMu.Unlock()
	// An arriving request can use the current pass. A source change may
	// be newer than that pass's reading, so retain one successor for it.
	if b.healQueued || b.healing && !b.healPublished && !sourceEvent {
		return
	}
	b.healQueued = true
	b.recovery <- struct{}{}
}

func (b *runtimeHostBindings) recover(ctx context.Context, refresh func(context.Context)) {
	b.recoveryMu.Lock()
	signal := b.retryChannelLocked()
	b.recoveryMu.Unlock()
	delay := 250 * time.Millisecond
	for {
		var tick <-chan time.Time
		var timer *time.Timer
		if b.retrying.Load() {
			timer = time.NewTimer(delay)
			tick = timer.C
		} else {
			delay = 250 * time.Millisecond
		}
		select {
		case <-ctx.Done():
			if timer != nil {
				timer.Stop()
			}
			return
		case <-signal:
			if timer != nil {
				timer.Stop()
			}
			continue
		case <-tick:
			delay = min(delay*2, time.Minute)
		case <-b.recovery:
			if timer != nil {
				timer.Stop()
			}
		}
		b.recoveryMu.Lock()
		select {
		case <-b.recovery:
		default:
		}
		if b.retrying.Load() {
			b.attempts++
		}
		b.healQueued, b.healing, b.healPublished = false, true, false
		b.recoveryMu.Unlock()
		startup := b.startedRights
		for ctx.Err() == nil {
			changed := b.stateChanged()
			current := b.current.Load()
			if current.hostRightsReady() && !current.held && !b.retrying.Load() {
				break
			}
			// The adopting owner refuses every refresh until it publishes
			// the view it claimed. Wait for that publication, or for startup
			// to finish or stop, then read the result.
			if current != nil && current.adopting {
				select {
				case <-changed:
				case <-startup:
					startup = nil
				case <-ctx.Done():
				}
				continue
			}
			if current == nil || current.pendingDone == nil {
				refresh(ctx)
				break
			}
			select {
			case <-current.pendingDone:
			case <-ctx.Done():
			}
		}
		b.recoveryMu.Lock()
		b.healing = false
		b.recoveryMu.Unlock()
		b.signalState()
	}
}

// invalidateHostBindings withdraws the published view after a failed read
// and reports whether a published view was withdrawn. The next provider
// change asks for a refresh (notifyWatchersContext).
func (p *runtimeProviders) invalidateHostBindings() bool {
	if p == nil || p.hostBindings == nil {
		return false
	}
	prior := p.hostBindings.current.Load()
	p.hostBindings.fence(0)
	return prior != nil && prior.view != nil
}

func (b *runtimeHostBindings) fence(delta int) *hostBindingPublication {
	return b.fenceWithWrite(delta, nil)
}

func (b *runtimeHostBindings) withdrawChangedHostBindings(files []providerFile) {
	desired := map[string]string{}
	for name, file := range selectedHostFiles(files) {
		if hostRightsDeclaration(file) && !file.Disabled {
			desired[name] = file.bindingID()
		}
	}
	for {
		prior := b.current.Load()
		if prior == nil || prior.view == nil {
			return
		}
		nextView := maps.Clone(prior.view)
		changed := false
		for name, declaration := range nextView {
			// Only a checked publication can establish repair.
			if declaration.damaged {
				continue
			}
			if binding, ok := desired[name]; !ok || binding != declaration.binding {
				delete(nextView, name)
				changed = true
			}
		}
		if !changed {
			return
		}
		next := *prior
		next.view = nextView
		if b.swapCurrent(prior, &next) {
			return
		}
	}
}

func (b *runtimeHostBindings) fenceWithWrite(delta int, write *hostAuthorityEdit, reason ...string) *hostBindingPublication {
	why := ""
	if len(reason) > 0 {
		why = reason[0]
	}
	for {
		prior := b.current.Load()
		next := &hostBindingPublication{pending: delta, reason: why}
		if prior != nil {
			if prior.adopting && delta > 0 {
				return nil
			}
			next.pending += prior.pending
			next.adopting, next.adopted = prior.adopting, prior.adopted
			next.refreshAfterAdoption = prior.refreshAfterAdoption
			next.write = prior.write
			if write == nil && delta != 0 && prior.view != nil {
				next.view = prior.view
				next.legacyHeld = prior.legacyHeld
				// A view kept across a reread proves the hosts it lists. The
				// next complete view alone proves that a host is absent.
				next.stamp, next.held = prior.stamp, true
				next.rightsPending = prior.rightsPending
			}
		}
		if write != nil {
			next.write = hostBindingWrite{sequence: next.write.sequence + 1, owner: write}
		}
		if b.swapPending(prior, next) {
			return next
		}
	}
}

// swapPending gives each group of outstanding edits one completion signal.
// Only the final release closes it. A later reservation has its own signal.
func (b *runtimeHostBindings) swapPending(prior, next *hostBindingPublication) bool {
	var drained chan struct{}
	if prior != nil {
		drained = prior.pendingDone
	}
	if next.pending > 0 {
		if drained == nil {
			drained = make(chan struct{})
		}
		next.pendingDone = drained
	} else {
		next.pendingDone = nil
	}
	if !b.swapCurrent(prior, next) {
		return false
	}
	if next.pending == 0 && drained != nil {
		close(drained)
	}
	return true
}

type hostAuthorityEditKey struct{}

func (p *runtimeProviders) hostAuthorityEdit(ctx context.Context) *hostAuthorityEdit {
	owner, _ := ctx.Value(hostAuthorityEditKey{}).(*hostAuthorityEdit)
	if owner == nil || owner.bindings != p.hostBindings || !owner.active.Load() {
		return nil
	}
	return owner
}

func (p *runtimeProviders) startHostAuthorityEdit(ctx context.Context, name string) (context.Context, func(context.Context)) {
	if p == nil || p.hostBindings == nil || p.hostAuthorityEdit(ctx) != nil {
		return ctx, func(context.Context) {}
	}
	owner := &hostAuthorityEdit{bindings: p.hostBindings, name: name}
	finish := p.startHostBindingEditFor(owner, false)
	if finish == nil {
		return ctx, nil
	}
	owner.active.Store(true)
	return context.WithValue(ctx, hostAuthorityEditKey{}, owner), func(settle context.Context) {
		owner.active.Store(false)
		finish(settle)
	}
}

func (p *runtimeProviders) beginHostAuthorityEdit(ctx context.Context, name string) (context.Context, func()) {
	ctx, finish := p.startHostAuthorityEdit(ctx, name)
	if finish == nil {
		return ctx, nil
	}
	return ctx, func() { finish(ctx) }
}

func (p *runtimeProviders) beginHostBindingEdit(ctx context.Context, reason ...string) func() {
	why := ""
	if len(reason) > 0 {
		why = reason[0]
	}
	finish := p.startHostBindingEditFor(nil, true, why)
	if finish == nil {
		return nil
	}
	return func() { finish(ctx) }
}

func (p *runtimeProviders) beginHostRemovalEdit(ctx context.Context, name string) (context.Context, func()) {
	ctx, finish := p.startHostAuthorityEdit(ctx, name)
	if finish == nil {
		return ctx, nil
	}
	return ctx, func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), decisionBudget)
		defer cancel()
		finish(cleanup)
	}
}

func (p *runtimeProviders) startHostBindingEdit() func(context.Context) {
	return p.startHostBindingEditFor(nil, false, "")
}

func (p *runtimeProviders) startHostBindingEditFor(owner *hostAuthorityEdit, checkedRefresh bool, reason ...string) func(context.Context) {
	why := ""
	if len(reason) > 0 {
		why = reason[0]
	}
	if p == nil || p.hostBindings == nil {
		return func(context.Context) {}
	}
	b := p.hostBindings
	if b.fenceWithWrite(1, owner, why) == nil {
		return nil
	}
	return func(ctx context.Context) {
		publication := b.fence(-1)
		if publication.pending != 0 {
			// Transfer a complete checked refresh to the concrete remaining
			// writer. A failed Router read supplies no recovery intent.
			if checkedRefresh && ctx.Err() == nil && !b.routerFailed.Load() {
				p.requestHostBindingStartupRetry(hostBindingRetry{pending: publication.pendingDone, displaced: true})
			}
			return
		}
		if err := p.reconcileHostBindingsRead(ctx, false, checkedRefresh); err != nil && (!checkedRefresh || ctx.Err() == nil) {
			p.report(err)
		}
	}
}

// recordDirectHostWrite invalidates continuity for an authority write that
// did not pass through a named Registry edit. Its caller holds the relevant
// source lock and the existing startup admission.
func (p *runtimeProviders) recordDirectHostWrite(ctx context.Context) {
	if p == nil || p.hostBindings == nil || p.hostAuthorityEdit(ctx) != nil {
		return
	}
	b := p.hostBindings
	if prior := b.current.Load(); prior != nil && prior.adopted {
		b.fenceWithWrite(0, &hostAuthorityEdit{bindings: b})
	}
}

// republishHostBindings asks for the host binding view again after a direct
// write ends. recordDirectHostWrite withdrew the view before the write; no
// Registry edit is left to publish it.
func (p *runtimeProviders) republishHostBindings() {
	if p != nil {
		p.hostBindings.requestSourceRecovery()
	}
}

// recordApplicationHostLoss runs under the offer store lock before removing
// the offer. Physical loss cannot wait for adoption. An active adopter takes
// responsibility for notifying the watchers after releasing its locks.
func (p *runtimeProviders) recordApplicationHostLoss() bool {
	if p == nil || p.hostBindings == nil {
		return false
	}
	b := p.hostBindings
	for {
		prior := b.current.Load()
		var next hostBindingPublication
		if prior != nil {
			next = *prior
		}
		next.view = nil
		next.write = hostBindingWrite{sequence: next.write.sequence + 1}
		next.refreshAfterAdoption = next.adopting
		if b.swapCurrent(prior, &next) {
			return next.refreshAfterAdoption
		}
	}
}

// recordHostReplacement records the exact CAS successor before completing
// its edit. An intervening authority admission makes the chain unproved.
func (p *runtimeProviders) recordHostReplacement(ctx context.Context, old, next providerFile) {
	p.recordHostReplacements(ctx, hostBindingIDs([]providerFile{old}), []providerFile{next})
}

func (p *runtimeProviders) recordHostReplacements(ctx context.Context, before map[string]string, after []providerFile) {
	owner := p.hostAuthorityEdit(ctx)
	if owner == nil {
		return
	}
	replacements := make(map[string]hostBindingReplacement)
	for name, next := range selectedHostFiles(after) {
		from := before[name]
		if from == "" || next.Disabled || !hostRightsDeclaration(next) || owner.name != "" && owner.name != name {
			continue
		}
		to := next.bindingID()
		if from != to {
			replacements[name] = hostBindingReplacement{from: from, to: to}
		}
	}
	if len(replacements) == 0 {
		return
	}
	b := p.hostBindings
	for {
		current := b.current.Load()
		if current.write.owner != owner {
			return
		}
		updated := *current
		updated.write.replacements = replacements
		if b.swapCurrent(current, &updated) {
			return
		}
	}
}

// recordStandingCarry keeps the binding move of a re-registration the
// registry carried under its standing Keep rule (registry_v3_standing_keep.go):
// the same program image, kept record and declarer standing, and a facet
// that serves nothing the kept one did not. The person's grants on that host
// follow it to the exact committed successor even when another authority
// edit overlapped and left the write chain unproved.
func (p *runtimeProviders) recordStandingCarry(before map[string]string, after []providerFile) {
	if p == nil || p.hostBindings == nil {
		return
	}
	b := p.hostBindings
	for name, next := range selectedHostFiles(after) {
		from := before[name]
		if from == "" || next.Disabled || !hostRightsDeclaration(next) {
			continue
		}
		if to := next.bindingID(); to != from {
			b.standingMu.Lock()
			if b.standing == nil {
				b.standing = make(map[string]hostBindingReplacement)
			}
			b.standing[name] = hostBindingReplacement{from: from, to: to}
			b.standingMu.Unlock()
		}
	}
}

// standingCarry is the recorded standing move of name from before to after.
func (b *runtimeHostBindings) standingCarry(name string, before, after hostBindingDeclaration) bool {
	b.standingMu.Lock()
	defer b.standingMu.Unlock()
	carry, ok := b.standing[name]
	return ok && after.serving && carry.from == before.binding && carry.to == after.binding
}

func (b *runtimeHostBindings) settleStandingCarry(name string) {
	b.standingMu.Lock()
	delete(b.standing, name)
	b.standingMu.Unlock()
}

func hostBindingIDs(files []providerFile) map[string]string {
	bindings := make(map[string]string, len(files))
	for name, file := range selectedHostFiles(files) {
		if hostRightsDeclaration(file) {
			bindings[name] = file.bindingID()
		}
	}
	return bindings
}

func selectedHostFiles(files []providerFile) map[string]providerFile {
	out := make(map[string]providerFile, len(files))
	for _, listed := range files {
		file := listed.servingFile()
		name := file.Declaration.Name
		if _, chosen := out[name]; !chosen {
			out[name] = file
		}
	}
	return out
}

var errHostAdoptionActive = errors.New("host permissions: startup adoption in progress")

// reserveStartupHostMutation covers direct authority writers that run under
// their existing owner lock. It never waits or reconciles at that lock.
func (p *runtimeProviders) reserveStartupHostMutation() func() {
	if p == nil || p.hostBindings == nil {
		return func() {}
	}
	b := p.hostBindings
	for {
		prior := b.current.Load()
		var next hostBindingPublication
		if prior != nil {
			if prior.adopted {
				return func() {}
			}
			if prior.adopting {
				return nil
			}
			next = *prior
		}
		next.view = nil
		next.pending++
		if b.swapPending(prior, &next) {
			return func() { b.fence(-1) }
		}
	}
}

// joinStartupHostMutation is used outside the Registry and Book locks. The
// existing writer reservation keeps adoption from claiming between admission
// and the operation's own source and authority checks.
func (p *runtimeProviders) joinStartupHostMutation(ctx context.Context, needsView bool) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if p == nil || p.hostBindings == nil {
		return func() {}, nil
	}
	b := p.hostBindings
	if b.startupStopped.Load() {
		return nil, errHostAdoptionActive
	}
	if !needsView || b.startedView == nil {
		if finish := p.reserveStartupHostMutation(); finish != nil {
			return finish, nil
		}
	}
	if b.startedView == nil {
		return nil, errHostAdoptionActive
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-b.startedView:
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if b.startupStopped.Load() {
		return nil, errHostAdoptionActive
	}
	// Every host authority edit withdraws the view until its publication.
	// A caller that needs the view waits for the next one within its own
	// deadline: a person's Allow answered while the Presenter registers the
	// model host saves once that registration publishes.
	for needsView {
		changed := b.stateChanged()
		if b.current.Load().hostRightsReady() {
			break
		}
		select {
		case <-ctx.Done():
			return nil, errHostAdoptionActive
		case <-changed:
		}
		if b.startupStopped.Load() {
			return nil, errHostAdoptionActive
		}
	}
	finish := p.reserveStartupHostMutation()
	if finish == nil {
		return nil, errHostAdoptionActive
	}
	return finish, nil
}

// The runtime owns one signal for all displaced first-view attempts. Only a
// checked publication or shutdown releases its waiters.
func (b *runtimeHostBindings) finishStartup() {
	if b != nil && b.startedView != nil {
		b.startupSignal.Do(func() { close(b.startedView) })
	}
}

func (b *runtimeHostBindings) finishRightsStartup() {
	if b.startedRights != nil {
		b.rightsSignal.Do(func() { close(b.startedRights) })
	}
}

func (b *runtimeHostBindings) stopStartup() {
	if b != nil {
		b.startupStopped.Store(true)
		b.finishStartup()
		b.finishRightsStartup()
		b.finishStartupRead()
	}
}

// Replaying a saved program removal requires the adopted Rights profile as
// well as a checked Registry view. A degraded view does not release it.
func (p *runtimeProviders) hostRightsReadyAfter(registryReady <-chan struct{}) <-chan struct{} {
	if registryReady != nil && p != nil && p.hostBindings != nil && p.hostBindings.startedRights != nil {
		return p.hostBindings.startedRights
	}
	return registryReady
}

func (p *runtimeProviders) startupHostViewLive() bool {
	return p == nil || p.hostBindings == nil || !p.hostBindings.startupStopped.Load()
}

func (b *runtimeHostBindings) finishAdoption(claim *hostBindingPublication) (*hostBindingPublication, bool, bool) {
	for {
		prior := b.current.Load()
		next := &hostBindingPublication{pending: prior.pending, adopted: b.adopted, write: prior.write}
		if b.swapCurrent(prior, next) {
			return next, prior == claim, prior.refreshAfterAdoption
		}
	}
}

// selectedHostDeclaration reads the effective declaration at a fenced
// registry edit. A served predecessor waits for the person's Keep.
func (p *runtimeProviders) selectedHostDeclaration(name string) (providerFile, error) {
	files, err := p.selectedHostDeclarations()
	if err != nil {
		return providerFile{}, err
	}
	for _, file := range files {
		if file.Declaration.Name == name && hostRightsDeclaration(file) {
			return file, nil
		}
	}
	return providerFile{}, nil
}

func (p *runtimeProviders) selectedHostDeclarations() ([]providerFile, error) {
	var evidence providerReadEvidence
	files, _, _, err := p.readWithDisabledObserved(true, &evidence)
	if err != nil {
		return nil, err
	}
	if evidence.incomplete {
		return nil, errors.New("host permissions: incomplete registry snapshot")
	}
	return servingView(files), nil
}

// hostRightsDeclaration reports a declaration the router can list as a host,
// which has a binding in the host view. A native engine is listed for its
// declared models or for the models it states itself.
func hostRightsDeclaration(f providerFile) bool {
	d := f.Declaration
	return d.host() || d.remote() || (len(d.Models) > 0 || d.liveModels()) && len(d.mediatedInferenceProfiles()) > 0
}

func (p *runtimeProviders) hostBindingView(ctx context.Context) (hostBindingView, error) {
	return p.observedHostBindingView(ctx, &providerReadEvidence{})
}

func (p *runtimeProviders) observedHostBindingView(ctx context.Context, evidence *providerReadEvidence) (hostBindingView, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	files, _, _, err := p.readWithDisabledObservedContext(ctx, true, evidence, true)
	if cause := ctx.Err(); cause != nil {
		return nil, cause
	}
	if err != nil {
		return nil, err
	}
	if evidence.incomplete {
		return nil, errors.New("host permissions: incomplete registry snapshot")
	}
	out := hostBindingView{}
	for name := range evidence.damagedHosts {
		out[name] = hostBindingDeclaration{damaged: true}
	}
	for _, file := range servingView(files) {
		if hostRightsDeclaration(file) {
			if file.disabledWhy == programUnverifiedReason {
				return nil, errUnprovedHost
			}
			out[file.Declaration.Name] = hostBindingDeclaration{
				binding: file.bindingID(), declarer: file.DeclaredBy,
				product: p.shippedProvider(file), serving: !file.Disabled,
			}
		}
	}
	return out, nil
}

func keepsBoundHostPermits(before, after hostBindingDeclaration) bool {
	return before.binding != "" && after.binding != "" && (before.product && after.product ||
		before.declarer == after.declarer && identity.ValidSubjectProgram(before.declarer))
}

// adoptHostsBeforeReady settles the Registry generation before the runtime
// announces readiness. Only the adoption failure stops startup.
func (p *runtimeProviders) adoptHostsBeforeReady(ctx context.Context, report func(error)) (<-chan struct{}, error) {
	if p == nil {
		return nil, nil
	}
	var ready <-chan struct{}
	if p.hostBindings != nil {
		ready = p.hostBindings.startedView
	}
	if err := p.captureHostBindingsBeforeStartup(ctx); err != nil {
		report(err)
	}
	if p.hostBindings != nil {
		defer p.hostBindings.finishStartupRead()
	}
	if hostAdoptionStarting != nil {
		hostAdoptionStarting(p)
	}
	if err := p.adoptAtStartup(ctx); err != nil {
		return nil, err
	}
	if err := p.reconcileHostBindings(ctx, true); err != nil {
		report(err)
	}
	return ready, nil
}

// hostAdoptionStarting, when set, runs as startup begins the host adoption.
var hostAdoptionStarting func(*runtimeProviders)

func (b *runtimeHostBindings) finishStartupRead() {
	if b != nil && b.startupRead != nil {
		b.startupReadOnce.Do(func() { close(b.startupRead) })
	}
}

func (p *runtimeProviders) captureHostBindingsBeforeStartup(ctx context.Context) error {
	if p.hostBindings == nil {
		return nil
	}
	b := p.hostBindings
	b.mu.Lock()
	defer b.mu.Unlock()
	previous, err := p.hostBindingView(ctx)
	if err != nil {
		return err
	}
	b.previous = previous
	return nil
}

// reconcileHostBindings runs outside the registry and provider locks. Rights
// can consult its atomic publication while it settles the policy changes.
func (p *runtimeProviders) reconcileHostBindings(ctx context.Context, startup bool) error {
	return p.reconcileHostBindingsRead(ctx, startup, false)
}

func (p *runtimeProviders) reconcileHostBindingsRead(ctx context.Context, startup, checkedRefresh bool) error {
	next, err := p.reconcileHostBindingsOnce(ctx, startup, false, checkedRefresh)
	if err == nil && next != (hostBindingRetry{}) {
		p.requestHostBindingStartupRetry(next)
		return nil
	}
	if err == nil {
		p.reportUnpublishedHostBindings()
	}
	return err
}

// reportUnpublishedHostBindings logs a reconciliation that ended with no
// published view and no edit left to publish one. The next provider change
// asks for a refresh (notifyWatchersContext). Before the runtime starts
// reconciling, and after it stops, no view is expected and nothing is logged.
func (p *runtimeProviders) reportUnpublishedHostBindings() {
	b := p.hostBindings
	if b == nil {
		return
	}
	b.mu.Lock()
	running := b.started && !b.startupStopped.Load()
	b.mu.Unlock()
	if !running {
		return
	}
	current := b.current.Load()
	if current == nil || current.view != nil || current.pending != 0 || current.adopting {
		return
	}
	reason := "a newer edit withdrew it"
	if b.routerFailed.Load() {
		reason = "the last router read was incomplete"
	}
	p.report(fmt.Errorf("host permissions: the binding view waits for the next change: %s (reason: %s)", reason, current.reason))
}

// Every startup attempt hands off to the same owner until Rights has an exact
// publication. Keep one pending request while the owner is running.
func (p *runtimeProviders) requestHostBindingStartupRetry(next hostBindingRetry) {
	b := p.hostBindings
	b.mu.Lock()
	ctx := b.startupContext
	if ctx == nil || ctx.Err() != nil || b.startupStopped.Load() {
		b.mu.Unlock()
		return
	}
	b.startupNext = next
	start := !b.startupRetry
	b.startupRetry = true
	b.mu.Unlock()
	if start {
		go p.retryHostBindingStartup(ctx)
	}
}

func (p *runtimeProviders) retryHostBindingStartup(ctx context.Context) {
	b := p.hostBindings
	for {
		b.mu.Lock()
		next := b.startupNext
		b.startupNext = hostBindingRetry{}
		if b.startupContext == nil || b.startupStopped.Load() || ctx.Err() != nil || next == (hostBindingRetry{}) {
			b.startupRetry = false
			b.mu.Unlock()
			return
		}
		b.mu.Unlock()
		p.recheckHostBindingStartup(ctx, next)
	}
}

// A standalone Registry repair may release its admission while holding the
// directory lock. This startup owner waits off that lock. The fresh Registry
// read joins the writer's directory unlock before entering Rights.
func (p *runtimeProviders) recheckHostBindingStartup(ctx context.Context, next hostBindingRetry) {
	b := p.hostBindings
	for next != (hostBindingRetry{}) && ctx.Err() == nil && !b.startupStopped.Load() {
		if next.pending != nil {
			select {
			case <-ctx.Done():
				return
			case <-b.startedRights:
				return
			case <-next.pending:
			}
		}
		// Each new displacement proves another writer superseded our read.
		// Its successor inherits startup's checked intent even when that
		// writer already drained. A failed read returns no successor.
		var err error
		next, err = p.reconcileHostBindingsOnce(ctx, false, true, false)
		if err != nil {
			if ctx.Err() == nil {
				p.report(err)
			}
			return
		}
	}
}

// startupDisplaced is called under the binding owner after a checked snapshot
// loses custody. The writer may already have drained its pending signal.
func (b *runtimeHostBindings) startupDisplaced() hostBindingRetry {
	if b.startupContext == nil {
		return hostBindingRetry{}
	}
	return hostBindingRetry{pending: b.current.Load().pendingDone, displaced: true}
}

func (p *runtimeProviders) reconcileHostBindingsOnce(ctx context.Context, startup, retry, checkedRefresh bool) (_ hostBindingRetry, err error) {
	if p == nil || p.hostBindings == nil {
		return hostBindingRetry{}, nil
	}
	b := p.hostBindings
	// Settlers must see the published view, and run outside its edit owner.
	var report func() error
	defer func() {
		if report != nil {
			err = errors.Join(err, report())
		}
	}()
	refreshAfterAdoption := false
	observerCtx := context.Background()
	defer func() {
		if refreshAfterAdoption {
			p.notifyStartupHosts(observerCtx)
		}
	}()
	ready, rightsReady := false, false
	b.mu.Lock()
	defer func() {
		b.mu.Unlock()
		if ready {
			b.finishStartup()
		}
		if rightsReady {
			b.finishRightsStartup()
		}
	}()
	if b.startupStopped.Load() && (!b.firstView || b.startupContext != nil) {
		return hostBindingRetry{}, nil
	}
	if startup && !b.started {
		b.started = true
		b.startupContext = ctx
	}
	if !b.started || retry && b.startupContext == nil {
		return hostBindingRetry{}, nil
	}
	// Ordinary reconciliation also settles writes that already committed.
	// Startup reads belong to the runtime's live startup context.
	readCtx := context.Background()
	policyCtx := ctx
	if b.startupContext != nil {
		readCtx = b.startupContext
		observerCtx = readCtx
		if checkedRefresh {
			// The runtime owns adoption, but a checked refresh still
			// owns its own source proof. Neither may outlive the other.
			startup := &startupHostSurveyScope{lifetime: readCtx}
			var release func()
			readCtx, release = startup.bind(ctx)
			defer release()
		}
		policyCtx = readCtx
	} else if startup || checkedRefresh {
		readCtx = ctx
	}
	if err := readCtx.Err(); err != nil {
		return hostBindingRetry{}, err
	}
	var fence *hostBindingPublication
	var stamp hostSourceStamp
	var next hostBindingView
	var evidence providerReadEvidence
	for attempt := 0; ; attempt++ {
		fence = b.current.Load()
		if fence == nil {
			fence = b.fence(0)
		}
		if fence.pending != 0 {
			return b.startupDisplaced(), nil
		}
		if b.routerFailed.Load() {
			return hostBindingRetry{}, nil
		}
		evidence = providerReadEvidence{stamp: &stamp}
		next, err = p.observedHostBindingView(readCtx, &evidence)
		if err != nil {
			p.failedHostRead(err)
			return hostBindingRetry{}, err
		}
		if b.current.Load() == fence {
			break
		}
		// A Registry observation may itself have completed an admitted
		// repair. Give the now-settled owner one new read before adoption.
		if b.adopted || attempt != 0 {
			return b.startupDisplaced(), nil
		}
	}
	if b.router != nil {
		for _, routed := range b.router.Hosts() {
			// Paired runtimes have their own name-keyed permission. A
			// declared host, however, must agree with the route we publish.
			host, declared := next[routed.Name]
			if (declared || strings.HasPrefix(routed.BindingID, providerBindingPrefix)) &&
				(!host.serving || host.binding != routed.BindingID) {
				p.failedHostRead(errHostSourceChanged)
				return hostBindingRetry{}, fmt.Errorf("host permissions for %s: router declaration is changing", routed.Name)
			}
		}
	}
	if err := readCtx.Err(); err != nil {
		return hostBindingRetry{}, err
	}
	if b.startupContext != nil && b.startupContext.Err() != nil {
		return hostBindingRetry{}, b.startupContext.Err()
	}
	policyCtx, report = b.rights.policy.DeferOnChange(policyCtx)
	var problems []error
	legacyHeld := false
	if !b.adopted {
		current := make(map[string]string, len(next))
		for name, host := range next {
			if host.serving {
				current[name] = host.binding
			}
		}
		// An edit that already owns the publication displaces this exact
		// read. Once claimed, writers refuse before authority effects
		// until the profile change and its receipts finish.
		claim := &hostBindingPublication{adopting: true, write: fence.write}
		if !b.swapCurrent(fence, claim) {
			return b.startupDisplaced(), nil
		}
		intact := false
		func() {
			defer func() { fence, intact, refreshAfterAdoption = b.finishAdoption(claim) }()
			err = b.rights.adoptCheckedHosts(policyCtx, current, evidence.damaged, p.report)
			legacyHeld = evidence.damaged && errors.Is(err, rights.ErrHostBindingUnavailable)
			b.adopted = err == nil
		}()
		if !intact {
			return b.startupDisplaced(), err
		}
		if err != nil {
			// Registry and Router custody are already proved. Release the
			// first-view gate without lending the snapshot to Rights. A
			// subsequent checked source can retry the failed policy adoption.
			problems = append(problems, err)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(b.previous)) {
		if !b.adopted {
			break
		}
		if b.current.Load() != fence {
			return b.startupDisplaced(), errors.Join(problems...)
		}
		before, after := b.previous[name], next[name]
		if before.binding == after.binding || b.removed[name] {
			continue
		}
		// One named authority edit is an ordered successor. Additional or
		// unnamed commits may have served another owner in the meantime.
		observed := max(b.publishedWrite, b.carriedWrite[name])
		replacement, proved := fence.write.replacements[name]
		chained := proved && fence.write.sequence > observed && fence.write.sequence-observed == 1 &&
			replacement.from == before.binding && replacement.to == after.binding
		// A standing carry proved its own successor at the registry edit.
		// Either proof carries a bound permit only between hosts with
		// product standing or the same declarer (host-allow-binding).
		if !(chained || b.standingCarry(name, before, after)) || !keepsBoundHostPermits(before, after) {
			continue
		}
		_, err = b.rights.policy.RebindHost(policyCtx, name, before.binding, after.binding)
		if err != nil {
			problems = append(problems, fmt.Errorf("host permissions for %s: %w", name, err))
			continue
		}
		// Rights already committed this move. A concurrent edit can displace
		// publication, but its next carry must start from the saved binding.
		b.previous[name] = after
		if b.carriedWrite == nil {
			b.carriedWrite = make(map[string]uint64)
		}
		b.carriedWrite[name] = fence.write.sequence
		b.settleStandingCarry(name)
	}
	if err := readCtx.Err(); err != nil {
		return hostBindingRetry{}, errors.Join(append(problems, err)...)
	}
	if b.startupContext != nil && b.startupContext.Err() != nil {
		return hostBindingRetry{}, errors.Join(append(problems, b.startupContext.Err())...)
	}
	if !b.publishBindings(fence, &hostBindingPublication{view: next, legacyHeld: legacyHeld, stamp: stamp, adopted: b.adopted, rightsPending: !b.adopted, write: fence.write}) {
		return b.startupDisplaced(), errors.Join(problems...)
	}
	rightsReady = b.adopted
	if checkedRefresh && ctx.Err() == nil {
		// A complete live publication may supersede a canceled survey.
		// Route collection, or a failed final Registry read, cannot.
		p.startupEngineSurvey.Store(startupHostSurveyFrom(ctx))
	}
	if b.adopted {
		b.setReadRetry(false, nil)
	}
	b.hostBindingPublished()
	b.previous = maps.Clone(next)
	b.publishedWrite = fence.write.sequence
	clear(b.carriedWrite)
	clear(b.removed)
	if !b.firstView {
		b.firstView = true
		ready = true
	}
	if rightsReady {
		b.startupContext = nil
	}
	return hostBindingRetry{}, errors.Join(problems...)
}
