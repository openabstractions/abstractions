package main

import (
	"context"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	"github.com/openabstractions/abstraction-provider-kit/go/modelfiles"
	"github.com/openabstractions/abstraction-provider-kit/go/residency"
	rightsservice "github.com/openabstractions/abstraction-rights/go/authorization"
	localsource "github.com/openabstractions/abstraction-storage-over-local-stores/go/source"
	storage "github.com/openabstractions/abstraction-storage/go"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
)

type runtimeBorrow struct {
	rights    *runtimeRights
	providers *runtimeProviders
	models    atomic.Pointer[borrowInventory]
	// Only the inventory refresh goroutine writes the last installed set.
	installed []string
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
	observed := b.models.Load()
	if !observed.containsCurrent(resource) {
		return false
	}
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
	s.mu.Lock()
	child, ok := s.child.(interface {
		PID() int
		StartTime() time.Time
	})
	sameChild := ok && child.PID() == process.PID && child.StartTime().Equal(process.StartTime)
	s.mu.Unlock()
	if !sameChild {
		return false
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
	programs, sources := b.shippedPrograms()
	resources := borrowModelResources(current, shippedStores(designated, sources))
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
