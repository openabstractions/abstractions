package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	cas "github.com/openabstractions/abstraction-cas/go"
	configwire "github.com/openabstractions/abstraction-config/go/abstraction/config"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	router "github.com/openabstractions/abstraction-router/go"
	"github.com/openabstractions/abstraction-storage-over-local-stores/go/source"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	"github.com/openabstractions/abstraction-storage/go/layout"
	"github.com/openabstractions/abstraction-storage/go/storeconfig"
)

// Each provider program the runtime starts reads the stores its own
// recipes name from one store list of its own, in the store configuration
// format the provider's store reader takes from INVENTORYD_CONFIG. The list
// names exactly the stores a recipe object of the provider's facets names,
// each with the entry the runtime's own configuration gives that store,
// copied as it stands. A store the runtime does not configure is left out.
// The list is a hint: the runtime never reads it back and derives no right
// from it. It lives in the account's runtime folder, one file per provider.
//
// The runtime writes the list at each start of the provider and sets the
// variable. When the provider's recipes change it writes the list again;
// when the list gains a store, the provider ends once its open answers
// finish and the next call starts it with the new list. A list that only
// loses stores takes effect at the next start.

// inventoryConfigVariable names the store list a provider reads.
const inventoryConfigVariable = "INVENTORYD_CONFIG"

// providerStoreListsDir is the folder of the lists in the runtime's state.
const providerStoreListsDir = "provider-stores"

// heldPlacesDir is the runtime's folder of held names in its state.
const heldPlacesDir = "held"

// providerStoreListLimit bounds one list file.
const providerStoreListLimit = 1 << 20

// providerStoreLists is the runtime's writer of the lists.
type providerStoreLists struct {
	dir string
	// entries answers the runtime's own configuration entry of each store
	// it configures, by store name; false when the configuration could not
	// be read.
	entries func(ctx context.Context) (map[string]source.ExtraRoot, bool)
	// held is the held folder inside the root Download uses; empty names
	// no oa-models entry.
	held atomic.Pointer[string]
	// holdings answers what the composed inventory holds, as the router was
	// last told it.
	holdings func() []router.HeldObject
	// facets answers the provider facets a declaration's program registers
	// under the declaration's name.
	facets func(ctx context.Context, d providerDeclaration) ([]registration.ProviderFacet, bool)

	mu sync.Mutex
	// started is the stores each running provider started with, by
	// declaration name.
	started map[string][]string
}

// providerStoreListName is the file name of d's list: one file per
// declaration name and program.
func providerStoreListName(d providerDeclaration) string {
	sum := sha256.Sum256([]byte(d.Name + "\x00" + identity.NormalizeSubjectProgram(d.Program)))
	return hex.EncodeToString(sum[:16]) + ".json"
}

// recipeStores are the stores the recipe objects of facets name, sorted,
// each only where held, the composed inventory as the router was told it,
// holds that object in that store by the digest the recipe states for it,
// with hashed or foreign evidence. An object whose recipe states no digest
// counts only when hosted reports it as a model the runtime hosted, by
// its name in the store; a store a package names alone gives nothing.
func recipeStores(facets []registration.ProviderFacet, held []router.HeldObject, hosted func(store, object string) bool) []string {
	seen := map[string]bool{}
	for _, f := range facets {
		for _, r := range f.Recipes {
			for _, o := range r.Objects {
				if o.Store != "" && recipeObjectHeld(r, o, held, hosted) {
					seen[o.Store] = true
				}
			}
		}
	}
	return slices.Sorted(maps.Keys(seen))
}

// recipeObjectHeld reports whether held holds o, an object of recipe r,
// in o's store. The digest o states is its own, else the one r states for
// o's role.
func recipeObjectHeld(r registration.ModelRecipe, o registration.RecipeObject, held []router.HeldObject, hosted func(store, object string) bool) bool {
	digest := o.Digest
	if digest == "" {
		for _, other := range r.Objects {
			if other.Role == o.Role && other.Digest != "" {
				digest = other.Digest
				break
			}
		}
	}
	if digest == "" && (hosted == nil || o.Object == "" || !hosted(o.Store, o.Object)) {
		return false
	}
	return slices.ContainsFunc(held, func(h router.HeldObject) bool {
		if h.Store != o.Store {
			return false
		}
		if digest != "" {
			return h.Digest == digest && (h.Evidence == content.EvidenceHashed || h.Evidence == content.EvidenceForeign)
		}
		return h.Object == o.Object || slices.Contains(h.Names, o.Object)
	})
}

// providerStoreList is the list of stores: each one entries configures, as
// it stands, in store order. listed names them.
func providerStoreList(stores []string, entries map[string]source.ExtraRoot) (config source.Config, listed []string) {
	config.ExtraRoots = []source.ExtraRoot{}
	for _, store := range stores {
		if e, ok := entries[store]; ok && e.Store == store {
			config.ExtraRoots = append(config.ExtraRoots, e)
			listed = append(listed, store)
		}
	}
	return config, listed
}

// current answers d's list and the stores it names; ok is false when the
// registrations could not be read.
func (l *providerStoreLists) current(ctx context.Context, d providerDeclaration) (source.Config, []string, bool) {
	if l == nil || l.facets == nil || l.entries == nil {
		return source.Config{}, nil, false
	}
	facets, ok := l.facets(ctx, d)
	if !ok {
		return source.Config{}, nil, false
	}
	entries, ok := l.entries(ctx)
	if !ok {
		return source.Config{}, nil, false
	}
	var held []router.HeldObject
	if l.holdings != nil {
		held = l.holdings()
	}
	config, listed := providerStoreList(recipeStores(facets, held, runtimeHosted(d)), entries)
	return config, listed, true
}

// write replaces d's list file with config when it differs, atomically.
func (l *providerStoreLists) write(d providerDeclaration, config source.Config) (string, error) {
	if l.dir == "" || !filepath.IsAbs(l.dir) {
		return "", errors.New("the runtime names no folder for store lists")
	}
	if err := os.MkdirAll(l.dir, 0o700); err != nil {
		return "", err
	}
	raw, err := json.Marshal(config)
	if err != nil {
		return "", err
	}
	path := filepath.Join(l.dir, providerStoreListName(d))
	if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, raw) {
		return path, nil
	}
	return path, cas.ReplaceLimit(path, providerStoreListLimit, raw)
}

// launchEnvironment writes d's list for the provider's start and answers
// the variable naming it when the list names a store. An inventory source
// gets no list and no variable. A list that cannot be read or written writes one
// log line, and the provider starts with the list it had before, or with
// none; the stores that list names are what it started with, so the next
// readable pass starts it again only for a store that list lacks.
func (l *providerStoreLists) launchEnvironment(ctx context.Context, d providerDeclaration) []string {
	if l == nil || slices.Contains(d.Contracts, storageInventorySource) {
		return nil
	}
	config, listed, ok := l.current(ctx, d)
	path := filepath.Join(l.dir, providerStoreListName(d))
	if ok {
		written, err := l.write(d, config)
		if err != nil {
			log.Printf("providers: the store list of %s is not written and its last one stays: %v", d.Name, err)
			ok = false
		} else {
			path = written
		}
	}
	if !ok {
		// The provider starts with the last list, and records the stores
		// that list names; with no readable list it starts with none.
		listed = nil
		if last, err := source.LoadConfig(path); err == nil && l.dir != "" {
			for _, r := range last.ExtraRoots {
				listed = append(listed, r.Store)
			}
		}
	}
	// A list that names no store sets no variable, so a value the
	// provider's environment already gives passes through.
	var env []string
	if len(listed) > 0 {
		env = []string{inventoryConfigVariable + "=" + path}
	}
	l.mu.Lock()
	if l.started == nil {
		l.started = map[string][]string{}
	}
	l.started[d.Name] = listed
	l.mu.Unlock()
	return env
}

// refresh writes the list of each running provider again and answers the
// declarations whose list gained a store since the provider started.
func (l *providerStoreLists) refresh(ctx context.Context, running []providerDeclaration) []string {
	if l == nil {
		return nil
	}
	var gained []string
	for _, d := range running {
		l.mu.Lock()
		started, known := l.started[d.Name]
		l.mu.Unlock()
		if !known {
			continue
		}
		config, listed, ok := l.current(ctx, d)
		if !ok {
			continue
		}
		if _, err := l.write(d, config); err != nil {
			log.Printf("providers: the store list of %s is not written and its last one stays: %v", d.Name, err)
			continue
		}
		if slices.ContainsFunc(listed, func(s string) bool { return !slices.Contains(started, s) }) {
			gained = append(gained, d.Name)
		}
	}
	return gained
}

// forget drops what a provider started with once it no longer runs.
func (l *providerStoreLists) forget(name string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	delete(l.started, name)
	l.mu.Unlock()
}

// newProviderStoreLists is the writer of the runtime whose state folder
// is state.
func (p *runtimeProviders) newProviderStoreLists(state string) *providerStoreLists {
	l := &providerStoreLists{dir: filepath.Join(state, providerStoreListsDir), facets: p.declarationFacets,
		holdings: func() []router.HeldObject { return offerHeldObjects(p) }}
	l.entries = func(ctx context.Context) (map[string]source.ExtraRoot, bool) {
		return p.configuredStoreEntries(ctx, l.heldRoot())
	}
	return l
}

// useDownloadRoot places the held folder inside root, the folder the
// runtime hands Download, where a hard link to a finished result can be
// made.
func (l *providerStoreLists) useDownloadRoot(root string) {
	if l == nil || root == "" || !filepath.IsAbs(root) {
		return
	}
	held := filepath.Join(root, heldPlacesDir)
	l.held.Store(&held)
}

// heldRoot is the held folder, or empty before the download root is known.
func (l *providerStoreLists) heldRoot() string {
	if l == nil {
		return ""
	}
	if h := l.held.Load(); h != nil {
		return *h
	}
	return ""
}

// configuredStoreEntries is the runtime's own configuration entry of each
// store the inventory accepted: the held folder as oa-models, and each
// store an inventory source's store configuration file names that the
// runtime accepted for that source (declared by its app, outside the
// reserved names unless the source is Setup's own, and permitted by
// inventory.provide), as that file gives it. A store the
// storage.local_store_roots setting names takes the setting's folder and
// file key only as the inventory service accepts that folder; a refused
// folder leaves the store out. A file that cannot be read writes one log
// line and gives none. It answers false when the setting could not be
// read.
func (p *runtimeProviders) configuredStoreEntries(ctx context.Context, held string) (map[string]source.ExtraRoot, bool) {
	out := map[string]source.ExtraRoot{}
	if held != "" {
		out[heldPlaceStore] = source.ExtraRoot{Store: heldPlaceStore, Path: held}
	}
	var folders map[string]string
	if p.storeRootsSetting != nil {
		roots, err := p.storeRootsSetting(ctx)
		if err != nil {
			log.Printf("providers: the store lists stay as they are: the store folders setting could not be read: %v", err)
			return nil, false
		}
		folders = roots
	}
	p.mu.Lock()
	supervisors := slices.Collect(maps.Values(p.supervisors))
	p.mu.Unlock()
	slices.SortFunc(supervisors, func(a, b *providerSupervisor) int {
		return strings.Compare(a.file.Declaration.Name, b.file.Declaration.Name)
	})
	for _, s := range supervisors {
		d := s.file.Declaration
		if s.file.Disabled || !slices.Contains(d.Contracts, storageInventorySource) {
			continue
		}
		accepted := map[string]bool{}
		for _, resource := range s.filterSetupInventory(ctx, s.acceptedInventoryStores()) {
			accepted[strings.TrimPrefix(resource, "store:")] = true
		}
		if len(accepted) == 0 {
			continue
		}
		args := d.Arguments
		for i := 0; i+1 < len(args); i++ {
			if args[i] != "--config" || !filepath.IsAbs(args[i+1]) {
				continue
			}
			config, err := source.LoadConfig(args[i+1])
			if err != nil {
				log.Printf("providers: the store configuration of %s is left out of the store lists: %v", d.Name, err)
				continue
			}
			for _, root := range config.ExtraRoots {
				if _, taken := out[root.Store]; taken || root.Store == "" || !accepted[root.Store] {
					continue
				}
				if folder, named := folders[root.Store]; named && slices.Contains(args, "--config-roots-only") {
					chosen := p.acceptedStoreFolder(ctx, root.Store, folder)
					if chosen == nil {
						log.Printf("providers: the store %s is left out of the store lists: the inventory refuses its folder %s", root.Store, folder)
						continue
					}
					root.Path, root.ExpectedFileKey = chosen.Path, chosen.ExpectedFileKey
				}
				out[root.Store] = root
			}
		}
	}
	return out, true
}

// acceptedStoreFolder is store's folder as the inventory service accepts
// it, with its file key, read with the environment the runtime gives its
// providers; nil when the service refuses it.
func (p *runtimeProviders) acceptedStoreFolder(ctx context.Context, store, folder string) *source.ExtraRoot {
	env := p.providerChildEnvironment()
	getenv := func(key string) string {
		for i := len(env) - 1; i >= 0; i-- {
			if k, v, ok := strings.Cut(env[i], "="); ok && strings.EqualFold(k, key) {
				return v
			}
		}
		return ""
	}
	home, _ := layout.ProcessHome()
	roots := source.AcceptedStoreRoots(ctx, source.Env{GOOS: runtime.GOOS, Getenv: getenv, Home: home}, layout.Current(), map[string]string{store: folder})
	if len(roots) != 1 {
		return nil
	}
	return &roots[0]
}

// declarationFacets are the provider facets named d.Name that d's program
// registers in an enabled registration.
func (p *runtimeProviders) declarationFacets(ctx context.Context, d providerDeclaration) ([]registration.ProviderFacet, bool) {
	if p.registrationDirectory == nil {
		return nil, false
	}
	dir := p.registrationDirectory()
	if dir == nil {
		return nil, false
	}
	want := identity.NormalizeSubjectProgram(d.Program)
	var out []registration.ProviderFacet
	err := dir.readOfferRegistration(ctx, func(s *applicationV3Registrations) error {
		for _, key := range s.programKeys() {
			if key != want {
				continue
			}
			record, ok := s.programRecord(key)
			if !ok || record.State != registration.StateEnabled {
				continue
			}
			spec, err := s.programSpec(ctx, key, nil)
			if err != nil {
				return err
			}
			for _, facet := range spec.Providers {
				if facet.Name == d.Name {
					out = append(out, facet)
				}
			}
		}
		return nil
	})
	return out, err == nil
}

// runtimeHosted reports the recipe objects without a digest that the
// runtime wrote for d: the models the person hosted through the runtime,
// and those 0.9.0 and earlier hosted, whose recipes carry no digest. An
// engine package's provider names its own recipes in its root's
// declaration; an object that declaration names is the package's own and
// is not reported. A program outside an engine package's root has no
// object reported.
func runtimeHosted(d providerDeclaration) func(store, object string) bool {
	root := packageRootOf(d.Program)
	if root == "" {
		return nil
	}
	raw, err := readLimited(filepath.Join(root, packageDeclarationFile), providerStoreListLimit)
	if err != nil {
		log.Printf("providers: the declaration of %s cannot be read, so no hosted model without a digest enters its store list: %v", d.Name, err)
		return nil
	}
	spec, err := registration.DecodeRegistrationSpec(raw)
	if err != nil {
		log.Printf("providers: the declaration of %s cannot be read, so no hosted model without a digest enters its store list: %v", d.Name, err)
		return nil
	}
	own := map[string]bool{}
	for _, f := range spec.Providers {
		for _, r := range f.Recipes {
			for _, o := range r.Objects {
				own[o.Store+"\x00"+o.Object] = true
			}
		}
	}
	return func(store, object string) bool { return !own[store+"\x00"+object] }
}

// relaunchForStoreLists ends each running provider whose store list gained
// a store once its open answers finish; the next call starts it again with
// the new list.
func (p *runtimeProviders) relaunchForStoreLists(ctx context.Context) {
	lists := p.storeLists
	if lists == nil {
		return
	}
	p.mu.Lock()
	supervisors := slices.Collect(maps.Values(p.supervisors))
	p.mu.Unlock()
	var running []providerDeclaration
	for _, s := range supervisors {
		if s.liveServerChild() != nil {
			running = append(running, s.file.Declaration)
		}
	}
	for _, name := range lists.refresh(ctx, running) {
		p.mu.Lock()
		cur := p.supervisors[name]
		p.mu.Unlock()
		if cur == nil || cur.liveServerChild() == nil {
			continue
		}
		p.mu.Lock()
		if p.supervisors[name] != cur || p.retiring[name] != nil || p.closingLocked() {
			p.mu.Unlock()
			continue
		}
		old := p.beginRetirementLocked(name)
		next := newProviderSupervisor(p, old.launchFile())
		p.supervisors[name] = next
		p.mu.Unlock()
		lists.forget(name)
		log.Printf("providers: %s starts again with its new store list once its open answers finish", name)
		p.finishRetirement(name, old, next)
	}
}

// storeRootsSetting reads the storage.local_store_roots setting, the store
// folders the person chose, by store name. An unset setting is none.
func storeRootsSetting(reader func() (typedContextReader, error)) func(context.Context) (map[string]string, error) {
	return func(ctx context.Context) (map[string]string, error) {
		config, err := reader()
		if err != nil {
			return nil, err
		}
		result, err := config.ReadTypedContext(ctx, []string{storeconfig.StoreRootsKey})
		if err != nil {
			return nil, err
		}
		if result.Outcome != configwire.ReadOutcomeRead {
			return nil, fmt.Errorf("the setting reads %v", result.Outcome)
		}
		for _, entry := range result.Entries {
			if entry.Key == storeconfig.StoreRootsKey && entry.Value != nil && entry.Value.Kind == configwire.ValueKindTextMap {
				return entry.Value.TextMap, nil
			}
		}
		return map[string]string{}, nil
	}
}

// heldFolder is the runtime's held folder inside the root Download uses,
// the root of every held name and of the store lists' oa-models entry;
// empty before the download root is known.
func (p *runtimeProviders) heldFolder() string { return p.storeLists.heldRoot() }
