package main

import (
	"context"
	"fmt"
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

// reservedStore reports a store name reserved for OA's own inventory.
func reservedStore(name string) bool {
	if reservedPictureStore(name) {
		return true
	}
	return strings.EqualFold(name, packageStoreName)
}

func reservedPictureStore(name string) bool { return strings.EqualFold(name, setupPictureStore) }

// reservedStoreReported keeps the declarations already reported for a
// reserved store, so a refresh repeats no line.
var reservedStoreReported sync.Map

// refuseReservedStore writes one line, once per program and store, saying
// the declaration's reserved store is refused.
func refuseReservedStore(report func(error), program, store string) {
	if _, seen := reservedStoreReported.LoadOrStore(program+"\x00"+strings.ToLower(store), true); seen || report == nil {
		return
	}
	if reservedPictureStore(store) {
		report(fmt.Errorf("runtime providers: the store %s is reserved for OA's picture inventory; the store is refused", store))
		return
	}
	report(fmt.Errorf("runtime providers: %s declares the store %s, which is OA's own model store; the store is refused", program, store))
}

// isPictureInventorySource identifies the one declaration eligible to provide
// the reserved store. Transport and inventory.provide still bind every call.
func (s *providerSupervisor) isPictureInventorySource(store string) bool {
	d := s.file.Declaration
	if store != setupPictureStore || d.Name != setupPictureProviderName ||
		s.file.registrationSource != registration.SourceOperator || s.file.Disabled ||
		d.Transport != transportNative || d.role() != wire.DeclarationRoleProvider ||
		!slices.Contains(d.Contracts, storageInventorySource) ||
		!slices.Equal(d.resources("store"), []string{setupPictureStore}) ||
		s.p.installation == "" || s.unavailableReason() != "" {
		return false
	}
	sibling := filepath.Join(filepath.Dir(s.p.installation), oaProgramFiles([]string{"inventoryd"})[0])
	same, err := identity.SameFile(d.Program, sibling)
	return err == nil && same
}

// filterPictureInventory rechecks the reserved store before using a probe's
// accepted list. It leaves the existing handling of other stores intact.
func (s *providerSupervisor) filterPictureInventory(ctx context.Context, accepted []string) []string {
	return slices.DeleteFunc(accepted, func(resource string) bool {
		store := strings.TrimPrefix(resource, "store:")
		if !reservedPictureStore(store) {
			return false
		}
		if !s.isPictureInventorySource(store) {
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
		if reservedStore(store) && !s.isPictureInventorySource(store) {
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
