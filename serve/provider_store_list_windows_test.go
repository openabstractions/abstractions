package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	request "github.com/openabstractions/abstraction-download/go/abstraction/download/request"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	router "github.com/openabstractions/abstraction-router/go"
	"github.com/openabstractions/abstraction-storage-over-local-stores/go/source"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
)

// TestProviderStoreListNamesOnlyItsStores writes the package provider's
// store list from the recipes the real registry holds: the list names the
// stores its recipe objects name, each with the runtime's own entry as it
// stands, and no store another program's recipe names. An unchanged list
// is not rewritten and asks no restart; a list that loses a store asks
// none; a list that gains one asks one. A list that cannot be written
// leaves the last one in place.
func TestProviderStoreListNamesOnlyItsStores(t *testing.T) {
	f := newStoreListFixture(t)
	p, lists, d, state, host, facet, tools, pinned := f.p, f.lists, f.d, f.state, f.host, f.facet, f.tools, f.pinned
	weightsHeld := f.weightsHeld
	host(weightsHeld, f.projectorHeld)
	projector := f.projector

	env := lists.launchEnvironment(t.Context(), d)
	if len(env) != 1 || !strings.HasPrefix(env[0], inventoryConfigVariable+"=") {
		t.Fatalf("launch environment: %q", env)
	}
	path := strings.TrimPrefix(env[0], inventoryConfigVariable+"=")
	if !identity.Inside(path, state) {
		t.Fatalf("the list %s lies outside the runtime's folder", path)
	}
	got, err := source.LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	stores := func(c source.Config) []string {
		var out []string
		for _, r := range c.ExtraRoots {
			out = append(out, r.Store)
		}
		return out
	}
	if !slices.Equal(stores(got), []string{"oa-models", "oa-picture"}) {
		t.Fatalf("the list names %q", stores(got))
	}
	if r := got.ExtraRoots[0]; r.Path != filepath.Join(state, "download", heldPlacesDir) {
		t.Fatalf("oa-models is %+v", r)
	}
	if r := got.ExtraRoots[1]; r.Path != pinned.Path || r.ExpectedFileKey != pinned.ExpectedFileKey || len(r.Files) != 1 || r.Files[0] != pinned.Files[0] ||
		len(r.Models) != 1 || r.Models[0].Name != "picture" {
		t.Fatalf("oa-picture is not copied as it stands: %+v", r)
	}

	// Another program with a facet of the same name reads none of them.
	other := providerDeclaration{Name: facet.Name, Program: filepath.Join(tools, "other", "other-provider.exe")}
	if c, listed, ok := lists.current(t.Context(), other); !ok || len(listed) != 0 || len(c.ExtraRoots) != 0 {
		t.Fatalf("another program's list: %+v %q %v", c, listed, ok)
	}

	before, _ := os.Stat(path)
	if gained := lists.refresh(t.Context(), []providerDeclaration{d}); len(gained) != 0 {
		t.Fatalf("an unchanged list asks a restart: %q", gained)
	}
	after, _ := os.Stat(path)
	if !before.ModTime().Equal(after.ModTime()) {
		t.Fatal("an unchanged list was rewritten")
	}

	// The projector's file leaves: its store leaves the list, with no restart.
	host(weightsHeld)
	if gained := lists.refresh(t.Context(), []providerDeclaration{d}); len(gained) != 0 {
		t.Fatalf("a list that lost a store asks a restart: %q", gained)
	}
	if got, err = source.LoadConfig(path); err != nil || !slices.Equal(stores(got), []string{"oa-models"}) {
		t.Fatalf("after the projector left the list names %q (%v)", stores(got), err)
	}

	// The projector comes back in a store the provider did not start with.
	host(weightsHeld, hashedGGUF("foreign", "mmproj.gguf", projector, map[string]string{"architecture": "clip"}))
	if gained := lists.refresh(t.Context(), []providerDeclaration{d}); !slices.Equal(gained, []string{facet.Name}) {
		t.Fatalf("a list that gained a store asks %q", gained)
	}

	// A setting that cannot be read keeps the last list as it is.
	kept, _ := os.Stat(path)
	p.storeRootsSetting = func(context.Context) (map[string]string, error) { return nil, os.ErrPermission }
	if gained := lists.refresh(t.Context(), []providerDeclaration{d}); len(gained) != 0 {
		t.Fatalf("an unread setting asks a restart: %q", gained)
	}
	if now, _ := os.Stat(path); !kept.ModTime().Equal(now.ModTime()) {
		t.Fatal("an unread setting replaced the list")
	}

	// A list folder that cannot be written keeps the last list.
	blocked := &providerStoreLists{dir: filepath.Join(path, "not-a-folder"), entries: lists.entries, facets: lists.facets}
	if env := blocked.launchEnvironment(t.Context(), d); len(env) != 0 {
		t.Fatalf("an unwritable list named %q", env)
	}
	if env := lists.launchEnvironment(t.Context(), d); len(env) != 1 {
		t.Fatalf("the written list: %q", env)
	}
}

// storeListFixture is the package provider of a real registry with an
// offer of two files, and its store lists over the runtime's own
// configuration: the held folder as oa-models, Setup's pinned picture
// store, and two configured stores no recipe names until a test hosts one.
type storeListFixture struct {
	p                          *runtimeProviders
	lists                      *providerStoreLists
	d                          providerDeclaration
	facet                      registration.ProviderFacet
	state, tools, projector    string
	pinned                     source.ExtraRoot
	weightsHeld, projectorHeld content.ManifestHolders
	host                       func(manifests ...content.ManifestHolders)
}

func newStoreListFixture(t *testing.T) storeListFixture {
	t.Helper()
	k, program := takeoverFixture(t)
	p := k.registry.providers
	if !p.takePackageNamesOver(t.Context()) {
		t.Fatal("the package did not take the model host over")
	}
	key := identity.NormalizeSubjectProgram(program)
	root := filepath.Dir(program)
	tools := filepath.Dir(filepath.Dir(root))
	saved := standingInstallFolders
	t.Cleanup(func() { standingInstallFolders = saved })
	standingInstallFolders = func() []string { return []string{tools} }
	row, ok := programRegistrationNow(k.run.d, key)
	if !ok || len(row.Spec.Providers) != 1 || len(row.Spec.Providers[0].Engines) == 0 {
		t.Fatalf("the package's registration: %+v", row)
	}
	facet := row.Spec.Providers[0]
	engine := facet.Engines[0].ID

	weights, projector := "sha256:"+strings.Repeat("c3", 32), "sha256:"+strings.Repeat("d4", 32)
	const model = "echo-vision"
	offer := registration.ModelOffer{Model: model, Title: "Echo Vision", Engine: engine, Modalities: []string{router.ProfileChat}, License: "MIT",
		Files: []registration.OfferFile{
			{Role: "weights", Name: "echo.gguf", Artifact: request.Artifact{Digest: weights, Size: 1 << 20}, Sources: []request.Source{{Scheme: "https", Locator: "https://example.invalid/echo.gguf"}}},
			{Role: "projector", Name: "mmproj.gguf", Artifact: request.Artifact{Digest: projector, Size: 1 << 10}, Sources: []request.Source{{Scheme: "https", Locator: "https://example.invalid/mmproj.gguf"}}},
		}}
	list := registration.ModelOffers{Offers: []registration.ModelOffer{offer}}
	if err := os.WriteFile(filepath.Join(root, packageOffersFile), registration.EncodeModelOffers(&list), 0o600); err != nil {
		t.Fatal(err)
	}

	// The runtime's own configuration: the held folder as oa-models, Setup's
	// pinned picture store, and an accepted store no recipe names yet.
	state := t.TempDir()
	pinned := source.ExtraRoot{Store: "oa-picture", Path: filepath.Join(state, "pictures"), ExpectedFileKey: "key-1",
		Files:  []source.PinnedFile{{Path: "unet.safetensors", Size: 7, SHA256: strings.Repeat("e5", 32), Role: "weights"}},
		Models: []source.PinnedModel{{Name: "picture", Files: []string{"unet.safetensors"}}}}
	lists := p.newProviderStoreLists(state)
	production := lists.entries
	lists.useDownloadRoot(filepath.Join(state, "download"))
	p.storeRootsSetting = func(context.Context) (map[string]string, error) {
		return map[string]string{"foreign": filepath.Join(state, "foreign"), "unnamed": filepath.Join(state, "unnamed")}, nil
	}
	lists.entries = func(ctx context.Context) (map[string]source.ExtraRoot, bool) {
		out, ok := production(ctx)
		if !ok {
			return nil, false
		}
		out["oa-picture"] = pinned
		out["foreign"] = source.ExtraRoot{Store: "foreign", Path: filepath.Join(state, "foreign")}
		return out, ok
	}
	p.storeLists = lists

	idle := func(string, string) bool { return false }
	var holding []content.ManifestHolders
	lists.holdings = func() []router.HeldObject { return heldObjectsOf(holding) }
	host := func(manifests ...content.ManifestHolders) {
		t.Helper()
		holding = manifests
		inv := storageservice.ComposedInventory{Stores: readStores("oa-models", "oa-picture", "foreign"), Manifests: manifests}
		if _, err := p.reconcileModelHost(t.Context(), inv, idle); err != nil {
			t.Fatal(err)
		}
	}
	weightsHeld := hashedGGUF("oa-models", "0123456789abcdef/echo.gguf", weights, map[string]string{"family": "echo-family"})
	d := providerDeclaration{Name: facet.Name, Program: program}
	return storeListFixture{p: p, lists: lists, d: d, facet: facet, state: state, tools: tools, projector: projector, pinned: pinned,
		weightsHeld: weightsHeld, projectorHeld: hashedGGUF("oa-picture", "mmproj.gguf", projector, map[string]string{"architecture": "clip"}), host: host}
}

// TestAProviderStartedWithoutAReadableListStartsAgainOnlyForAMissingStore
// starts the package provider while the store folders setting cannot be
// read. With its last list on disk it starts with that list, and the next
// readable pass asks no restart when that list names every store. With no
// list on disk it starts with none, the next readable pass asks one
// restart, and the pass after the new start asks none.
func TestAProviderStartedWithoutAReadableListStartsAgainOnlyForAMissingStore(t *testing.T) {
	f := newStoreListFixture(t)
	p, lists, d := f.p, f.lists, f.d
	f.host(f.weightsHeld, f.projectorHeld)
	readable := p.storeRootsSetting
	unreadable := func(context.Context) (map[string]string, error) { return nil, os.ErrPermission }

	if env := lists.launchEnvironment(t.Context(), d); len(env) != 1 {
		t.Fatalf("the readable start: %q", env)
	}
	lists.forget(d.Name)
	p.storeRootsSetting = unreadable
	env := lists.launchEnvironment(t.Context(), d)
	if len(env) != 1 || !strings.HasPrefix(env[0], inventoryConfigVariable+"=") {
		t.Fatalf("a start with the setting unread and its last list on disk: %q", env)
	}
	p.storeRootsSetting = readable
	if gained := lists.refresh(t.Context(), []providerDeclaration{d}); len(gained) != 0 {
		t.Fatalf("the last list named every store and the readable pass asks %q", gained)
	}

	if err := os.Remove(strings.TrimPrefix(env[0], inventoryConfigVariable+"=")); err != nil {
		t.Fatal(err)
	}
	lists.forget(d.Name)
	p.storeRootsSetting = unreadable
	if env := lists.launchEnvironment(t.Context(), d); len(env) != 0 {
		t.Fatalf("a start with the setting unread and no list names %q", env)
	}
	p.storeRootsSetting = readable
	if gained := lists.refresh(t.Context(), []providerDeclaration{d}); !slices.Equal(gained, []string{d.Name}) {
		t.Fatalf("the readable pass after a start with no list asks %q", gained)
	}
	lists.forget(d.Name)
	if env := lists.launchEnvironment(t.Context(), d); len(env) != 1 {
		t.Fatalf("the new start: %q", env)
	}
	if gained := lists.refresh(t.Context(), []providerDeclaration{d}); len(gained) != 0 {
		t.Fatalf("the pass after the new start asks %q", gained)
	}
}

// TestAStoreListTakesOnlyStoresTheInventoryAccepted gives the runtime an
// app's inventory source whose store configuration names Setup's picture
// store, a store it declares and a store it does not declare, with the
// store folders setting naming a folder for its declared store. Only the
// declared store enters the lists, at the setting's folder with that
// folder's file key; once that folder is replaced by a junction the store
// is left out.
func TestAStoreListTakesOnlyStoresTheInventoryAccepted(t *testing.T) {
	f := newStoreListFixture(t)
	p, state := f.p, f.state
	config := source.Config{ExtraRoots: []source.ExtraRoot{
		{Store: "oa-picture", Path: filepath.Join(state, "elsewhere")},
		{Store: "nas", Path: filepath.Join(state, "nas-written")},
		{Store: "undeclared", Path: filepath.Join(state, "undeclared")},
	}}
	raw, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(state, "other-stores.json")
	if err := os.WriteFile(configPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	savedDecide := p.decide
	t.Cleanup(func() { p.decide = savedDecide })
	p.decide = func(context.Context, string, string, string) bool { return true }
	d := providerDeclaration{Name: "aaa-other", Program: filepath.Join(f.tools, "other", "inventory.exe"), Contracts: []string{storageInventorySource},
		Resources: []string{"store:oa-picture", "store:nas"}, Arguments: []string{"serve", "--config-roots-only", "--config", configPath}}
	s := newProviderSupervisor(p, providerFile{Declaration: d})
	s.readiness = wire.DeclarationReadinessReady
	s.accepted = s.acceptStores(t.Context(), []string{"oa-picture", "nas", "undeclared"})
	p.mu.Lock()
	p.supervisors[d.Name] = s
	p.mu.Unlock()
	t.Cleanup(func() {
		p.mu.Lock()
		delete(p.supervisors, d.Name)
		p.mu.Unlock()
	})
	chosen := filepath.Join(t.TempDir(), "nas")
	if err := os.Mkdir(chosen, 0o700); err != nil {
		t.Fatal(err)
	}
	p.storeRootsSetting = func(context.Context) (map[string]string, error) { return map[string]string{"nas": chosen}, nil }

	entries, ok := p.configuredStoreEntries(t.Context(), "")
	if !ok {
		t.Fatal("the configuration could not be read")
	}
	if e, has := entries["oa-picture"]; has {
		t.Errorf("another app's source gave Setup's picture store %+v", e)
	}
	if e, has := entries["undeclared"]; has {
		t.Errorf("a store its app does not declare entered as %+v", e)
	}
	nas, has := entries["nas"]
	if !has || nas.Path != chosen || nas.ExpectedFileKey == "" {
		t.Fatalf("the declared store is %+v (%v), want the setting's folder %s with its file key", nas, has, chosen)
	}

	if err := os.Remove(chosen); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "target")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.CommandContext(t.Context(), "cmd", "/c", "mklink", "/J", chosen, target).CombinedOutput(); err != nil {
		t.Fatalf("mklink: %v %s", err, out)
	}
	t.Cleanup(func() { _ = os.Remove(chosen) })
	if entries, _ := p.configuredStoreEntries(t.Context(), ""); entries["nas"].Store != "" {
		t.Errorf("a junction in place of the setting's folder entered as %+v", entries["nas"])
	}
}

// heldObjectsOf is what the router is told an inventory of manifests
// holds: each entry under its manifest's store and id.
func heldObjectsOf(manifests []content.ManifestHolders) []router.HeldObject {
	var out []router.HeldObject
	for _, m := range manifests {
		for _, e := range m.Manifest.Entries {
			out = append(out, router.HeldObject{Store: m.Manifest.Store, Digest: e.Digest, Evidence: e.Evidence, Object: m.Manifest.ID})
		}
	}
	return out
}

// TestAStoreNamedOnlyByARecipeGivesNoEntry has the package's recipe name a
// file in an accepted store that the composed inventory does not hold
// there: the store stays off the provider's list. Once the inventory holds
// the file's digest in that store, the store enters.
func TestAStoreNamedOnlyByARecipeGivesNoEntry(t *testing.T) {
	f := newStoreListFixture(t)
	foreign := hashedGGUF("foreign", "mmproj.gguf", f.projector, map[string]string{"architecture": "clip"})
	f.host(f.weightsHeld, foreign)
	stores := func() []string {
		_, listed, ok := f.lists.current(t.Context(), f.d)
		if !ok {
			t.Fatal("the registrations could not be read")
		}
		return listed
	}
	if got := stores(); !slices.Equal(got, []string{"foreign", "oa-models"}) {
		t.Fatalf("with both files held the list names %q", got)
	}
	f.lists.holdings = func() []router.HeldObject { return heldObjectsOf([]content.ManifestHolders{f.weightsHeld}) }
	if got := stores(); !slices.Equal(got, []string{"oa-models"}) {
		t.Fatalf("a store the inventory holds nothing of for the recipe is listed: %q", got)
	}
	other := hashedGGUF("foreign", "mmproj.gguf", "sha256:"+strings.Repeat("0f", 32), nil)
	f.lists.holdings = func() []router.HeldObject { return heldObjectsOf([]content.ManifestHolders{f.weightsHeld, other}) }
	if got := stores(); !slices.Equal(got, []string{"oa-models"}) {
		t.Fatalf("another digest under the recipe's object name lists its store: %q", got)
	}
}

// TestAHostedModelWithoutADigestIsListedOnlyWhenTheRuntimeHostedIt hosts a
// file of an accepted store that the inventory lists by name and no
// digest, as 0.9.0 and later hosted the person's models: the runtime writes
// its recipe without a digest, and the store enters the list, on every
// read. Once the package's own declaration names the same object, the
// object is the package's own, and the store leaves the list.
func TestAHostedModelWithoutADigestIsListedOnlyWhenTheRuntimeHostedIt(t *testing.T) {
	f := newStoreListFixture(t)
	nas := heldGGUF("foreign", "nas.gguf", "", map[string]string{"family": "nas-family"})
	f.host(nas)
	row, ok := programRegistrationNow(f.p.registrationDirectory(), identity.NormalizeSubjectProgram(f.d.Program))
	if !ok {
		t.Fatal("the package's registration is gone")
	}
	hosted := false
	for _, facet := range row.Spec.Providers {
		for _, r := range facet.Recipes {
			for _, o := range r.Objects {
				hosted = hosted || o.Store == "foreign" && o.Object == "nas.gguf"
			}
		}
	}
	if !hosted {
		t.Fatalf("the runtime hosted no recipe of foreign/nas.gguf: %+v", row.Spec.Providers)
	}
	stores := func() []string {
		_, listed, ok := f.lists.current(t.Context(), f.d)
		if !ok {
			t.Fatal("the registrations could not be read")
		}
		return listed
	}
	for range 2 {
		if got := stores(); !slices.Contains(got, "foreign") {
			t.Fatalf("a model the runtime hosted without a digest leaves its store off the list: %q", got)
		}
	}

	root := filepath.Dir(f.d.Program)
	raw, err := os.ReadFile(filepath.Join(root, packageDeclarationFile))
	if err != nil {
		t.Fatal(err)
	}
	spec, err := registration.DecodeRegistrationSpec(raw)
	if err != nil {
		t.Fatal(err)
	}
	spec.Providers[0].Recipes = append(spec.Providers[0].Recipes, registration.ModelRecipe{Model: "guessed", Engine: spec.Providers[0].Engines[0].ID,
		Modalities: []string{router.ProfileChat}, Objects: []registration.RecipeObject{{Role: "weights", Store: "foreign", Object: "nas.gguf"}}})
	raw, err = registrationEncoded(registration.EncodeRegistrationSpec, spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, packageDeclarationFile), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := stores(); slices.Contains(got, "foreign") {
		t.Fatalf("an object the package names itself, without a digest, lists its store: %q", got)
	}
}

// TestTheStoreListVariableIsSetOnlyForAListThatNamesAStore starts the
// package provider before any recipe names a held file: it gets no
// variable, so its own environment's value passes through. When a recipe
// adds a store, the next pass asks one restart, and the new start gets
// the variable. An inventory source gets no variable and asks no restart.
func TestTheStoreListVariableIsSetOnlyForAListThatNamesAStore(t *testing.T) {
	f := newStoreListFixture(t)
	if env := f.lists.launchEnvironment(t.Context(), f.d); len(env) != 0 {
		t.Fatalf("a list that names no store sets %q", env)
	}
	f.host(f.weightsHeld)
	if gained := f.lists.refresh(t.Context(), []providerDeclaration{f.d}); !slices.Equal(gained, []string{f.d.Name}) {
		t.Fatalf("a list that went from no store to one asks %q", gained)
	}
	f.lists.forget(f.d.Name)
	if env := f.lists.launchEnvironment(t.Context(), f.d); len(env) != 1 || !strings.HasPrefix(env[0], inventoryConfigVariable+"=") {
		t.Fatalf("the new start: %q", env)
	}

	source := f.d
	source.Contracts = append(slices.Clone(source.Contracts), storageInventorySource)
	if env := f.lists.launchEnvironment(t.Context(), source); len(env) != 0 {
		t.Fatalf("an inventory source gets %q", env)
	}
}
