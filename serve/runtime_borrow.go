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
	localsource "github.com/openabstractions/abstraction-storage-over-local-stores/go/source"
	storage "github.com/openabstractions/abstraction-storage/go"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	"github.com/openabstractions/abstraction-storage/go/modelfiles"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
)

type runtimeBorrow struct {
	rights    *runtimeRights
	providers *runtimeProviders
	models    atomic.Pointer[borrowInventory]
	// Only the inventory refresh goroutine writes the last installed set.
	installed []string
	// unhashed are the models a shipped engine could borrow once their
	// digests are recorded (borrowHashTargets), from the last observation.
	unhashed atomic.Pointer[map[string]borrowHashTarget]
	// observedMu guards observed, closed and replaced after each observation
	// has written its rules.
	observedMu sync.Mutex
	observed   chan struct{}
	// sources are the designated inventory sources, read for the caller;
	// nil reads the providers' (runtimeProviders.inventorySources).
	sources func(context.Context) []storageservice.DesignatedSource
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
	subject, err := identity.SubjectOf(peer, listen.Program)
	if err != nil || subject.Account != b.rights.owner {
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
		s.mu.Lock()
		defer s.mu.Unlock()
		child, ok := s.child.(interface {
			PID() int
			StartTime() time.Time
		})
		return ok && child.PID() == process.PID && child.StartTime().Equal(process.StartTime)
	}
	if !sameChild() {
		return false
	}
	// Only the current lender's check waits for a model's hash, and proves
	// its occurrence again against the observation that carries the digest.
	if unhashed {
		if !b.awaitDigest(ctx, resource) {
			return false
		}
		observed = b.models.Load()
		if !sameChild() {
			return false
		}
	}
	b.providers.mu.Lock()
	defer b.providers.mu.Unlock()
	// A replacement can keep the same resource while retiring the
	// observation that this native occurrence was checked against.
	return ctx.Err() == nil && !b.providers.closed && b.providers.supervisors[residencyName] == s &&
		b.models.Load().containsCurrent(resource) && observed.generation.current()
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
	var programs, sources []string
	for _, s := range b.providers.sorted() {
		d := s.file.Declaration
		if d.remote() || d.host() || s.file.Disabled {
			continue
		}
		engine := d.Name == modelHostName || d.Name == pytorchName || d.Name == "pytorch"
		inventory := slices.Contains(d.Contracts, storageInventorySource)
		if (!engine && !inventory) || !b.providers.shippedProvider(s.file) {
			continue
		}
		if engine {
			programs = append(programs, d.Program)
		}
		if inventory {
			sources = append(sources, d.Program)
		}
	}
	slices.Sort(programs)
	return slices.Compact(programs), sources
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

func (b *runtimeBorrow) nextObservation() <-chan struct{} {
	b.observedMu.Lock()
	defer b.observedMu.Unlock()
	if b.observed == nil {
		b.observed = make(chan struct{})
	}
	return b.observed
}

// awaitDigest is a load about to borrow a model that has no recorded digest
// yet. The model's inventory source hashes it through Verify, once per
// file stamp; its digest record wakes an inventory refresh, whose
// observation writes the borrow rule. The load waits for that within its
// caller's deadline. A deadline that ends first reads false and logs one
// line: the engine reads the model's file this load, the hash goes on, and
// a later load borrows.
func (b *runtimeBorrow) awaitDigest(ctx context.Context, resource string) bool {
	next := b.nextObservation()
	if b.models.Load().containsCurrent(resource) {
		return true
	}
	var target borrowHashTarget
	var ok bool
	if unhashed := b.unhashed.Load(); unhashed != nil {
		target, ok = (*unhashed)[resource]
	}
	if !ok {
		return false
	}
	page, err := b.verify(ctx, target)
	if err == nil && page.Outcome != content.SourcePageOutcomePage {
		err = fmt.Errorf("verify: %s", page.Outcome)
	}
	if err != nil {
		b.reportDigest(fmt.Errorf("runtime Borrow: model %s has no recorded digest and could not be hashed; the engine reads its file: %w", target.id, err))
		return false
	}
	// An observation read while the source hashes can miss the model; the
	// load keeps waiting for the one that carries its digest.
	for {
		select {
		case <-next:
		case <-ctx.Done():
			b.reportDigest(fmt.Errorf("runtime Borrow: model %s is still being hashed; the engine reads its file this time, and a later load borrows it", target.id))
			return false
		}
		next = b.nextObservation()
		if b.models.Load().containsCurrent(resource) {
			return true
		}
	}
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
		if e.Locator == "" || !slices.Contains(localsource.LentRoles, e.Role) {
			continue
		}
		lent = append(lent, e.Role+" "+e.Digest)
		digested = digested && modelfiles.CheckDigest(e.Digest) == nil &&
			(e.Evidence == content.EvidenceHashed || e.Evidence == content.EvidenceNamed)
	}
	return lent, digested && len(lent) > 0
}
