package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	"github.com/openabstractions/abstraction-provider-kit/go/residency"
	rightsservice "github.com/openabstractions/abstraction-rights/go/authorization"
	storage "github.com/openabstractions/abstraction-storage/go"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	"github.com/openabstractions/abstraction-storage/go/modelfiles"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
	"github.com/openabstractions/abstraction-storage/go/storeconfig"
)

type runtimeBorrow struct {
	rights    *runtimeRights
	providers *runtimeProviders
	models    atomic.Pointer[borrowInventory]
	// Only the inventory refresh goroutine writes the last installed set.
	installed []string
	// counted is the last observation's borrowable models, models waiting
	// for a digest and borrowers, written by the same goroutine.
	counted [3]int
	// unhashed are the models a shipped engine could borrow once their
	// digests are recorded (borrowHashTargets), from the last observation.
	unhashed atomic.Pointer[map[string]borrowHashTarget]
	// observedMu guards observed, closed and replaced after each observation
	// has written its rules.
	observedMu sync.Mutex
	observed   chan struct{}
	// refreshed is the generation of the last inventory pass that
	// finished; nil until the first pass finishes.
	refreshed atomic.Pointer[inventoryGeneration]
	// sources are the designated inventory sources, read for the caller;
	// nil reads the providers' (runtimeProviders.inventorySources).
	sources func(context.Context) []storageservice.DesignatedSource
	// life ends with the runtime, and with it every hash check in flight.
	life context.Context
	// verifyMu guards verifying, the models whose hash check runs now, and
	// told, the models whose line was written.
	verifyMu  sync.Mutex
	verifying map[string]bool
	told      map[string]bool
}

// borrowHashTarget is a model with no recorded digest and the store whose
// shipped inventory source hashes it through Verify.
type borrowHashTarget struct {
	id, store string
}

// borrowInventory keeps the model evidence and the generations that can
// invalidate it in the same atomic publication.
type borrowInventory struct {
	resources  map[string]bool
	generation inventoryGeneration
}

func (m *borrowInventory) containsCurrent(resource string) bool {
	return m != nil && m.resources[resource] && m.generation.current()
}

func (b *runtimeBorrow) enforcer(previous rightsservice.AuthorizeEnforcer) rightsservice.AuthorizeEnforcer {
	return func(ctx context.Context, peer *identity.Peer, action, resource string) bool {
		if action == storage.BorrowAction {
			return b.authorize(ctx, peer, action, resource)
		}
		return previous != nil && previous(ctx, peer, action, resource)
	}
}

// authorize designates the current, native residencyd child for exactly
// Borrow on a locally observed model. Another instance of that same program
// cannot relay a subject to Rights.
func (b *runtimeBorrow) authorize(ctx context.Context, peer *identity.Peer, action, resource string) bool {
	if ctx.Err() != nil || action != storage.BorrowAction || peer == nil {
		return false
	}
	// The observation is read before the caller's proof: one that a refresh
	// retires meanwhile designates nothing.
	observed := b.models.Load()
	unhashed := !observed.containsCurrent(resource)
	subject, admission := identity.AdmitOwner(peer, listen.Program, b.rights.owner)
	if admission != identity.OwnerAdmitted {
		return false
	}
	process, err := peer.Process.AtLeast(identity.ProofKernel)
	if err != nil || process.Recycled || process.PID <= 0 || process.StartTime.IsZero() {
		return false
	}
	b.providers.mu.Lock()
	s := b.providers.supervisors[residencyName]
	b.providers.mu.Unlock()
	if s == nil || len(s.file.Declaration.lenderHolds()) == 0 || !identity.SameSubjectProgram(subject.Program, s.file.Declaration.Program) || !b.providers.shippedProvider(s.file) {
		return false
	}
	sameChild := func() bool {
		// The lock covers the read of the child; an inventory refresh reads
		// every supervisor meanwhile.
		s.mu.Lock()
		current := s.child
		s.mu.Unlock()
		child, ok := current.(interface {
			PID() int
			StartTime() time.Time
		})
		return ok && child.PID() == process.PID && child.StartTime().Equal(process.StartTime)
	}
	if !sameChild() {
		return false
	}
	// Only the current lender's check waits: for the inventory refresh in
	// flight, then for a model's hash. It proves its occurrence again
	// against the observation that carries the model.
	for {
		if unhashed {
			if !b.awaitRefresh(ctx, resource) && !b.awaitDigest(ctx, resource) {
				return false
			}
			observed = b.models.Load()
			if !sameChild() {
				return false
			}
		}
		b.providers.mu.Lock()
		held := ctx.Err() == nil && !b.providers.closed && b.providers.supervisors[residencyName] == s
		// A replacement can keep the same resource while retiring the
		// observation that this native occurrence was checked against.
		designated := held && b.models.Load().containsCurrent(resource) && observed != nil && observed.generation.current()
		b.providers.mu.Unlock()
		if designated {
			return true
		}
		if !held || observed == nil || observed.generation.current() {
			return false
		}
		// A refresh retired the observation during the check; the check
		// waits for it and proves the occurrence again.
		unhashed = true
	}
}

// observe reconciles exact installation rules from the same current native
// storage observations that can make a model available to the runtime, and
// the sources the runtime designated with the stores it accepted for each.
// An older rule remains stored but conveys no relay authority for a removed
// or unread model. The local resolver checks the same model again before
// lending.
func (b *runtimeBorrow) observe(ctx context.Context, current storageservice.ComposedInventory, designated []storageservice.DesignatedSource, generation inventoryGeneration) error {
	defer b.noteObserved()
	programs, sources := b.shippedPrograms()
	accepted := shippedStores(designated, sources)
	resources := borrowModelResources(current, accepted)
	unhashed := borrowHashTargets(current, accepted)
	b.unhashed.Store(&unhashed)
	if counts := [3]int{len(resources), len(unhashed), len(programs)}; counts != b.counted {
		b.counted = counts
		b.reportDigest(fmt.Errorf("runtime Borrow: %d models may be borrowed by %d engines; %d wait for a digest", counts[0], counts[2], counts[1]))
	}
	if !generation.current() {
		b.models.Store(nil)
		return nil
	}
	b.models.Store(&borrowInventory{resources: resources, generation: generation})
	var rules []installationRule
	targets := make(map[string][]string, len(programs))
	for resource := range resources {
		rules = append(rules, installationRule{storage.BorrowAction, resource})
		for _, program := range programs {
			targets[program] = append(targets[program], resource)
		}
	}
	signature := declaredSignature(targets)
	if b.rights.policyOutage || slices.Equal(signature, b.installed) {
		return nil
	}
	slices.SortFunc(rules, func(a, c installationRule) int { return strings.Compare(a.Resource, c.Resource) })
	if !generation.current() {
		return nil
	}
	if err := b.rights.installFor(ctx, programs, rules); err != nil {
		return err
	}
	b.installed = signature
	return nil
}

func (b *runtimeBorrow) shippedPrograms() ([]string, []string) {
	return b.providers.shippedEngines()
}

// shippedStores are the stores the runtime accepted for a shipped inventory
// source and for no other source (architect ruling 2026-12-06, 2). A store
// name is unique within one source only: a name another source is also
// accepted for names a store OA cannot tell apart from that source's.
func shippedStores(designated []storageservice.DesignatedSource, sources []string) map[string]bool {
	stores := map[string]bool{}
	foreign := map[string]bool{}
	for _, d := range designated {
		shipped := slices.ContainsFunc(sources, func(program string) bool { return identity.SameSubjectProgram(d.Program, program) })
		for _, store := range d.Stores {
			if shipped {
				stores[store] = true
			} else {
				foreign[store] = true
			}
		}
	}
	for store := range foreign {
		delete(stores, store)
	}
	return stores
}

// borrowModelResources are the models a shipped engine may borrow: a current
// model manifest in a read, local store with no domain that the runtime
// accepted for a shipped inventory source, each of whose lent entries carries
// a hashed or named sha256 digest. The lender proves those digests against
// the bytes at fill. An id two read stores publish with different lent
// digests is not enrolled (architect ruling 2026-12-06, 1). A store name the
// composition reports more than once is never qualified.
func borrowModelResources(current storageservice.ComposedInventory, accepted map[string]bool) map[string]bool {
	read := make(map[string]bool, len(current.Stores))
	qualified := make(map[string]bool, len(current.Stores))
	reported := make(map[string]int, len(current.Stores))
	for _, store := range current.Stores {
		reported[store.Name]++
		read[store.Name] = read[store.Name] || unreadReason(store) == ""
		qualified[store.Name] = reported[store.Name] == 1 && unreadReason(store) == "" && accepted[store.Name] &&
			store.Placement == content.PlacementLocal && store.Domain == ""
	}
	published := map[string][]string{}
	ambiguous := map[string]bool{}
	available := make(map[string]bool)
	for _, observed := range current.Manifests {
		m := observed.Manifest
		if !read[m.Store] || m.Kind != modelDescriptor || m.SupersededBy != "" || modelfiles.CheckDigest(m.ID) != nil {
			continue
		}
		lent, digested := lentDigests(m)
		if first, seen := published[m.ID]; seen && !slices.Equal(first, lent) {
			ambiguous[m.ID] = true
		} else if !seen {
			published[m.ID] = lent
		}
		if qualified[m.Store] && digested {
			available[m.ID] = true
		}
	}
	resources := make(map[string]bool, len(available))
	for id := range available {
		if !ambiguous[id] {
			resources[residency.ResourceModel(id)] = true
		}
	}
	return resources
}

// borrowHashTargets are the models borrowModelResources leaves out only
// because a lent entry has no digest yet: a current model manifest in a
// read, local store with no domain that the runtime accepted for one
// shipped inventory source, keyed by its borrow resource.
func borrowHashTargets(current storageservice.ComposedInventory, accepted map[string]bool) map[string]borrowHashTarget {
	reported := map[string]int{}
	for _, store := range current.Stores {
		reported[store.Name]++
	}
	local := map[string]bool{}
	for _, store := range current.Stores {
		local[store.Name] = reported[store.Name] == 1 && unreadReason(store) == "" && accepted[store.Name] &&
			store.Placement == content.PlacementLocal && store.Domain == ""
	}
	targets := map[string]borrowHashTarget{}
	for _, observed := range current.Manifests {
		m := observed.Manifest
		if !local[m.Store] || m.Kind != modelDescriptor || m.SupersededBy != "" || modelfiles.CheckDigest(m.ID) != nil {
			continue
		}
		if lent, digested := lentDigests(m); len(lent) > 0 && !digested {
			targets[residency.ResourceModel(m.ID)] = borrowHashTarget{id: m.ID, store: m.Store}
		}
	}
	return targets
}

// noteObserved wakes the loads waiting in awaitDigest once an observation
// has written its rules.
func (b *runtimeBorrow) noteObserved() {
	b.observedMu.Lock()
	defer b.observedMu.Unlock()
	if b.observed != nil {
		close(b.observed)
		b.observed = nil
	}
}

// finishRefresh records that an inventory pass of generation finished,
// whether or not it published an observation, and wakes the waiting loads.
func (b *runtimeBorrow) finishRefresh(generation inventoryGeneration) {
	b.refreshed.Store(&generation)
	b.noteObserved()
}

// awaitRefresh waits, within the caller's deadline, until the inventory
// pass that a provider start, registry or rights change scheduled has
// finished. It reports whether resource is in that pass's current
// observation. A pass whose generation a later change retired is followed
// by another, and the load waits for that one too.
func (b *runtimeBorrow) awaitRefresh(ctx context.Context, resource string) bool {
	for {
		next := b.nextObservation()
		if b.models.Load().containsCurrent(resource) {
			return true
		}
		if last := b.refreshed.Load(); last != nil && last.current() {
			return false
		}
		select {
		case <-next:
		case <-ctx.Done():
			return false
		}
	}
}

func (b *runtimeBorrow) nextObservation() <-chan struct{} {
	b.observedMu.Lock()
	defer b.observedMu.Unlock()
	if b.observed == nil {
		b.observed = make(chan struct{})
	}
	return b.observed
}

// awaitDigest is a load about to borrow a model that has no recorded digest
// yet. The load never waits for the check: the model's inventory source is
// asked through Verify, in the background and one check at a time per
// model, and the load reads false at once and the engine reads the model's
// file. The line for the model is written once. A recorded digest wakes an inventory refresh, whose
// observation writes the borrow rule. It reads true only when the current
// observation already carries the model.
func (b *runtimeBorrow) awaitDigest(ctx context.Context, resource string) bool {
	if b.models.Load().containsCurrent(resource) {
		return true
	}
	var target borrowHashTarget
	var ok bool
	if unhashed := b.unhashed.Load(); unhashed != nil {
		target, ok = (*unhashed)[resource]
	}
	if !ok || ctx.Err() != nil {
		return false
	}
	b.verifyMu.Lock()
	if b.verifying[target.id] {
		b.verifyMu.Unlock()
		return false
	}
	if b.verifying == nil {
		b.verifying, b.told = map[string]bool{}, map[string]bool{}
	}
	b.verifying[target.id] = true
	tell := !b.told[target.id]
	b.told[target.id] = true
	b.verifyMu.Unlock()
	check, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stop := func() bool { return false }
	if b.life != nil {
		stop = context.AfterFunc(b.life, cancel)
	}
	go func() {
		defer func() {
			stop()
			cancel()
			b.verifyMu.Lock()
			delete(b.verifying, target.id)
			b.verifyMu.Unlock()
		}()
		page, err := b.verify(check, target)
		if err == nil && page.Outcome != content.SourcePageOutcomePage {
			err = fmt.Errorf("verify: %s", page.Outcome)
		}
		if err != nil && check.Err() == nil {
			b.reportDigest(fmt.Errorf("runtime Borrow: model %s has no recorded digest and could not be hashed; the engine reads its file: %w", target.id, err))
		}
	}()
	if tell {
		b.reportDigest(fmt.Errorf("runtime Borrow: model %s has no recorded digest; the engine reads its file. Its inventory source hashes a file on a local drive, and a load after that borrows it", target.id))
	}
	return false
}

// verify asks the shipped inventory source of target's store, read for
// this caller, to hash target.
func (b *runtimeBorrow) verify(ctx context.Context, target borrowHashTarget) (content.SourcePage, error) {
	read := b.sources
	if read == nil {
		read = b.providers.inventorySources
	}
	_, shipped := b.shippedPrograms()
	for _, source := range read(ctx) {
		if source.Reader != nil && slices.Contains(source.Stores, target.store) &&
			slices.ContainsFunc(shipped, func(program string) bool { return identity.SameSubjectProgram(source.Program, program) }) {
			return source.Reader.Verify(target.id)
		}
	}
	return content.SourcePage{}, fmt.Errorf("no shipped inventory source reads store %s", target.store)
}

func (b *runtimeBorrow) reportDigest(err error) {
	if b.providers != nil && b.providers.report != nil {
		b.providers.report(err)
	}
}

// lentDigests is the role and digest of each of m's entries a residency loan
// carries, in manifest order, and whether there is at least one and each has
// a sha256 digest with hashed or named evidence.
func lentDigests(m content.Manifest) ([]string, bool) {
	var lent []string
	digested := true
	for _, e := range m.Entries {
		if e.Locator == "" || !slices.Contains(storeconfig.LentRoles, e.Role) {
			continue
		}
		lent = append(lent, e.Role+" "+e.Digest)
		digested = digested && modelfiles.CheckDigest(e.Digest) == nil &&
			(e.Evidence == content.EvidenceHashed || e.Evidence == content.EvidenceNamed)
	}
	return lent, digested && len(lent) > 0
}
