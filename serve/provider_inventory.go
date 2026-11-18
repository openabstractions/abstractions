package main

import (
	"context"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
)

// Inventory sources on the provider rail: abstraction.storage/inventory-source@1
// accepts a source only under an abstraction.storage/inventory.provide rule
// for the bound program and the named stores (content.thrift InventorySource).
// A declaration names the stores the person accepts as resources store:<name>;
// Declare writes the rule for each, and the runtime accepts a described store
// only when both hold.
const (
	ActionInventoryProvide   = "abstraction.storage/inventory.provide"
	providerAddWhy           = "provider add"
	setupPictureProviderName = "oa-setup-picture"
)

// ResourceStore is the rights resource of inventory.provide for one store.
func ResourceStore(name string) string { return "store:" + name }

// validProviderStores returns "resources" when an inventory source names no
// store. A store a declaration names without the inventory-source contract is
// file-backed: its provider publishes installed.json for the runtime to read
// (provider_installed.go).
func validProviderStores(d providerDeclaration) string {
	if slices.Contains(d.Contracts, storageInventorySource) && len(d.resources("store")) == 0 {
		return "resources"
	}
	return ""
}

// reservedStore reports a store name reserved for OA's own inventory: the
// package store and each of Setup's stores.
func reservedStore(name string) bool {
	return setupStore(strings.ToLower(name)) || strings.EqualFold(name, packageStoreName)
}

// setupInventoryProvider is the declaration name of the inventoryd Setup
// registers for one of its stores: oa-setup-picture for the picture store
// and oa-setup-chat-<id> for the chat store oa-chat-<id>. Every other store,
// the catalogue's included, has none.
func setupInventoryProvider(store string) string {
	if store == setupPictureStore {
		return setupPictureProviderName
	}
	if id, ok := strings.CutPrefix(store, "oa-chat-"); ok && setupStore(store) {
		return "oa-setup-chat-" + id
	}
	return ""
}

// reservedStoreReported keeps the declarations already reported for a
// reserved store, so a refresh repeats no line.
var reservedStoreReported sync.Map

// refuseReservedStore writes one line, once per program and store, saying
// the declaration's reserved store is refused.
func refuseReservedStore(report func(error), program, store string) {
	if _, seen := reservedStoreReported.LoadOrStore(program+"\x00"+strings.ToLower(store), true); seen || report == nil {
		return
	}
	if setupStore(strings.ToLower(store)) {
		report(fmt.Errorf("runtime providers: the store %s is reserved for Setup's own inventory; the store is refused", store))
		return
	}
	report(fmt.Errorf("runtime providers: %s declares the store %s, which is OA's own model store; the store is refused", program, store))
}

// isSetupInventorySource identifies the one declaration eligible to provide
// a store of Setup's: the operator's inventoryd beside this runtime,
// registered under the store's provider name and declaring that store alone.
// Transport and inventory.provide still bind every call.
func (s *providerSupervisor) isSetupInventorySource(store string) bool {
	d := s.file.Declaration
	name := setupInventoryProvider(store)
	if name == "" || d.Name != name ||
		s.file.registrationSource != registration.SourceOperator || s.file.Disabled ||
		d.Transport != transportNative || d.role() != wire.DeclarationRoleProvider ||
		!slices.Contains(d.Contracts, storageInventorySource) ||
		!slices.Equal(d.resources("store"), []string{store}) ||
		s.unavailableReason() != "" {
		return false
	}
	sibling := s.p.setupInventoryProgram()
	if sibling == "" {
		return false
	}
	same, err := identity.SameFile(d.Program, sibling)
	return err == nil && same
}

// setupInventoryProgram is the one inventoryd that may provide a store of
// Setup's: the one beside the installation, and on engine check's own
// runtime, which serves no installation, the one beside the runtime's own
// program, where the check holds an offer's files in its own picture store.
func (p *runtimeProviders) setupInventoryProgram() string {
	dir := ""
	switch {
	case p.installation != "":
		dir = filepath.Dir(p.installation)
	case p.packagesByPath:
		self, err := os.Executable()
		if err != nil {
			return ""
		}
		dir = filepath.Dir(filepath.Clean(self))
	default:
		return ""
	}
	return filepath.Join(dir, oasetup.OaProgramFiles([]string{"inventoryd"})[0])
}

// filterSetupInventory rechecks Setup's reserved stores before using a
// probe's accepted list. It leaves the handling of other stores intact.
func (s *providerSupervisor) filterSetupInventory(ctx context.Context, accepted []string) []string {
	return slices.DeleteFunc(accepted, func(resource string) bool {
		store := strings.TrimPrefix(resource, "store:")
		if !setupStore(strings.ToLower(store)) {
			return false
		}
		if !s.isSetupInventorySource(store) {
			refuseReservedStore(s.p.report, s.file.Declaration.Program, store)
			return true
		}
		return s.p.decide == nil || !s.p.decide(ctx, s.file.Declaration.Program, ActionInventoryProvide, resource)
	})
}

// acceptStores is the described stores the runtime accepts, as resources
// store:<name> in order: declared, eligible for any reservation and permitted by
// inventory.provide.
func (s *providerSupervisor) acceptStores(ctx context.Context, described []string) []string {
	declared := s.file.Declaration.resources("store")
	var accepted []string
	for _, store := range described {
		resource := ResourceStore(store)
		if !slices.Contains(declared, store) || slices.Contains(accepted, resource) {
			continue
		}
		if reservedStore(store) && !s.isSetupInventorySource(store) {
			refuseReservedStore(s.p.report, s.file.Declaration.Program, store)
			continue
		}
		if s.p.decide != nil && s.p.decide(ctx, s.file.Declaration.Program, ActionInventoryProvide, resource) {
			accepted = append(accepted, resource)
		}
	}
	slices.SortFunc(accepted, strings.Compare)
	return accepted
}
