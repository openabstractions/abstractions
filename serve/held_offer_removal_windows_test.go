//go:build windows

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	request "github.com/openabstractions/abstraction-download/go/abstraction/download/request"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	router "github.com/openabstractions/abstraction-router/go"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
)

// heldPair is an installed package offering one two-file model, both files
// downloaded by real Download jobs into the runtime's model store.
type heldPair struct {
	k       *keptModelHost
	p       *runtimeProviders
	bed     *packBed
	key     string
	model   string
	offer   registration.ModelOffer
	bodies  [][]byte
	digests []string
	runs    int
}

func newHeldPair(t *testing.T) *heldPair {
	t.Helper()
	k, program := takeoverFixture(t)
	p := k.registry.providers
	if !p.takePackageNamesOver(t.Context()) {
		t.Fatal("the package did not take the model host over")
	}
	h := &heldPair{k: k, p: p, key: identity.NormalizeSubjectProgram(program), model: "echo-pair"}
	// The test stands for the person's own command, compared as the
	// runtime compares its operators: by file identity, so an 8.3
	// spelling of the test's folder names the same program.
	self := testProgram(t)
	p.operatorCaller = func(program string) bool { return identity.SameSubjectProgram(program, self) }
	root := filepath.Dir(program)
	tools := filepath.Dir(filepath.Dir(root))
	saved := standingInstallFolders
	t.Cleanup(func() { standingInstallFolders = saved })
	standingInstallFolders = func() []string { return []string{tools} }
	row, ok := programRegistrationNow(k.run.d, h.key)
	if !ok || len(row.Spec.Providers) != 1 || len(row.Spec.Providers[0].Engines) == 0 {
		t.Fatalf("the package's registration: %+v", row)
	}
	h.bed = newPackBed(t, nil)
	h.offer = registration.ModelOffer{Model: h.model, Title: "Echo Pair", Engine: row.Spec.Providers[0].Engines[0].ID,
		Modalities: []string{router.ProfileChat}, License: "MIT"}
	for i, role := range []string{"weights", "projector"} {
		name := []string{"echo-a.gguf", "echo-b.gguf"}[i]
		body := append([]byte("GGUF\x03\x00\x00\x00"), bytes.Repeat([]byte{byte(0x30 + i)}, 8<<10)...)
		h.bodies = append(h.bodies, body)
		h.digests = append(h.digests, sha256Digest(body))
		h.bed.files[name] = body
		h.offer.Files = append(h.offer.Files, registration.OfferFile{Role: role, Name: name,
			Artifact: request.Artifact{Digest: h.digests[i], Size: int64(len(body))},
			Sources:  []request.Source{{Scheme: "http", Locator: h.bed.server.URL + "/" + name}}})
	}
	list := registration.ModelOffers{Offers: []registration.ModelOffer{h.offer}}
	if err := os.WriteFile(filepath.Join(root, packageOffersFile), registration.EncodeModelOffers(&list), 0o600); err != nil {
		t.Fatal(err)
	}
	p.heldPlacing = h.bed.packing.heldPlacing
	p.storeLists.useDownloadRoot(filepath.Join(h.bed.state, "jobs"))
	h.bed.packing.recipes = p.recipeDigests
	h.download(t)
	return h
}

// download runs one Download job per file; each run is a new request, as
// each Download click of the Panel is.
func (h *heldPair) download(t *testing.T) {
	t.Helper()
	h.runs++
	for i, f := range h.offer.Files {
		if got := h.bed.download(fmt.Sprintf("%d-%s", h.runs, f.Name), h.bodies[i], packTestOperator); !bytes.Equal(got, h.bodies[i]) {
			t.Fatalf("the download of %s is not the offered file", f.Name)
		}
	}
}

// pass is one held-offer pass as the inventory refresh runs it.
func (h *heldPair) pass(t *testing.T) registration.ProviderFacet {
	t.Helper()
	declared := storageservice.ComposedInventory{Stores: readStores("models")}
	if _, err := h.p.reconcileModelHostHolding(t.Context(), declared, h.bed.packing.packagesHeld(), func(string, string) bool { return false }); err != nil {
		t.Fatal(err)
	}
	row, _ := programRegistrationNow(h.k.run.d, h.key)
	return row.Spec.Providers[0]
}

func (h *heldPair) hosted(facet registration.ProviderFacet) bool {
	return slices.ContainsFunc(facet.Recipes, func(r registration.ModelRecipe) bool { return r.Model == h.model }) &&
		slices.Contains(facet.Models, registration.ScopedModel{Modality: router.ProfileChat, Model: h.model})
}

// names are the paths that name each downloaded file: its plain copy in
// Download's results and its link in the held folder.
func (h *heldPair) names(t *testing.T) []string {
	t.Helper()
	placer, plain, ok := h.bed.packing.heldPlacing(h.p.heldFolder())
	if !ok {
		t.Fatal("the model store is closed")
	}
	var out []string
	for i, d := range h.digests {
		if path, ok := plain(d); ok {
			out = append(out, path)
		}
		link := filepath.Join(placer.(heldPlaces).root, heldPlaceKey(d), h.offer.Files[i].Name)
		if _, err := os.Lstat(link); err == nil {
			out = append(out, link)
		}
	}
	return out
}

// unheld are the model files the Storage page offers for cleanup.
func (h *heldPair) unheld(t *testing.T) []string {
	t.Helper()
	models, err := h.bed.packing.modelStore().List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, m := range models {
		if slices.Contains(h.digests, m.Digest) {
			out = append(out, m.Digest)
		}
	}
	return out
}

// remove is the person's Remove of the model, as the Panel and "models
// unhost" send it: the package's registration replaced without the model's
// recipe and scoped model.
func (h *heldPair) remove(t *testing.T) {
	t.Helper()
	row, _ := programRegistrationNow(h.k.run.d, h.key)
	spec, err := cloneRegistrationSpec(row.Spec)
	if err != nil {
		t.Fatal(err)
	}
	facet := cloneProviderFacet(spec.Providers[0])
	facet.Recipes = slices.DeleteFunc(slices.Clone(facet.Recipes), func(r registration.ModelRecipe) bool { return r.Model == h.model })
	facet.Models = slices.DeleteFunc(slices.Clone(facet.Models), func(m registration.ScopedModel) bool { return m.Model == h.model })
	spec.Providers[0] = facet
	if out, err := h.k.native.Replace(t.Context(), row.Revision, *spec); err != nil || out.Outcome != registration.OutcomeApplied {
		t.Fatalf("the person's Remove: %+v %v", out, err)
	}
}

// storageRemove is the Storage page's removal of each file it lists of the
// model, through the runtime's model store with the binding it observed.
func (h *heldPair) storageRemove(t *testing.T) {
	t.Helper()
	store := h.bed.packing.modelStore()
	for _, d := range h.unheld(t) {
		o, err := store.Observe(t.Context(), d)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.Remove(t.Context(), d, o.Binding, func() error { return nil }); err != nil {
			t.Fatal(err)
		}
	}
}

// host is the person hosting the removed model again from the Panel, with
// the recipe it had.
func (h *heldPair) host(t *testing.T, recipe registration.ModelRecipe) {
	t.Helper()
	row, _ := programRegistrationNow(h.k.run.d, h.key)
	spec, err := cloneRegistrationSpec(row.Spec)
	if err != nil {
		t.Fatal(err)
	}
	facet := cloneProviderFacet(spec.Providers[0])
	facet.Recipes = append(slices.Clone(facet.Recipes), recipe)
	facet.Models = append(slices.Clone(facet.Models), registration.ScopedModel{Modality: router.ProfileChat, Model: h.model})
	spec.Providers[0] = facet
	if out, err := h.k.native.Replace(t.Context(), row.Revision, *spec); err != nil || out.Outcome != registration.OutcomeApplied {
		t.Fatalf("the person's Host: %+v %v", out, err)
	}
}

// plainBodies reports whether each downloaded file is on disk byte for byte.
func (h *heldPair) plainBodies(t *testing.T) bool {
	t.Helper()
	_, plain, ok := h.bed.packing.heldPlacing(h.p.heldFolder())
	if !ok {
		return false
	}
	for i, d := range h.digests {
		path, ok := plain(d)
		if !ok {
			return false
		}
		got, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(got, h.bodies[i]) {
			return false
		}
	}
	return true
}

// A finished two-file download gets a link per file and a recipe, and the
// Storage page offers neither file for cleanup. The person's Remove on the
// Models page takes the recipe and the links and leaves each file, which
// the Storage page lists again; its removal there leaves no name of either
// file.
func TestRecipeLinkKeepsAndFreesTheDownload(t *testing.T) {
	h := newHeldPair(t)
	if facet := h.pass(t); !h.hosted(facet) {
		t.Fatalf("the downloaded pair is not hosted: %+v", facet.Recipes)
	}
	if names := h.names(t); len(names) != 4 {
		t.Fatalf("each file should have its download and its link: %q", names)
	}
	if rows := h.unheld(t); len(rows) != 0 {
		t.Fatalf("the Storage page offers a hosted model's files: %v", rows)
	}
	h.remove(t)
	if facet := h.pass(t); h.hosted(facet) {
		t.Fatalf("the removed model is still hosted: %+v", facet.Recipes)
	}
	if names := h.names(t); len(names) != 2 || !h.plainBodies(t) {
		t.Fatalf("Remove should leave each downloaded file and no link: %q", names)
	}
	if rows := h.unheld(t); len(rows) != 2 {
		t.Fatalf("the Storage page does not list the removed model's files: %v", rows)
	}
	h.storageRemove(t)
	if names := h.names(t); len(names) != 0 {
		t.Fatalf("the Storage page's removal left names: %q", names)
	}
}

// A removed model stays removed at the next pass though its files are held
// again; hosting it again from the Panel clears the removal, and so does an
// accepted Download after a later Remove.
func TestRemovedModelStaysRemoved(t *testing.T) {
	h := newHeldPair(t)
	facet := h.pass(t)
	recipe := facet.Recipes[slices.IndexFunc(facet.Recipes, func(r registration.ModelRecipe) bool { return r.Model == h.model })]
	h.remove(t)
	h.pass(t)
	h.download(t)
	if facet := h.pass(t); h.hosted(facet) {
		t.Fatal("a file held again hosted the model the person removed")
	}
	h.host(t, recipe)
	if removed, _, err := h.p.modelHostRemovals(); err != nil || len(removed) != 0 {
		t.Fatalf("hosting the model again kept its removal: %v %v", removed, err)
	}
	if facet := h.pass(t); !h.hosted(facet) {
		t.Fatalf("the model hosted again is not hosted: %+v", facet.Recipes)
	}
	h.remove(t)
	h.pass(t)
	// The Panel's Download of the offer, once accepted, clears the removal.
	if err := h.p.clearModelHostRemoval(context.WithoutCancel(t.Context()), h.model); err != nil {
		t.Fatal(err)
	}
	h.download(t)
	if facet := h.pass(t); !h.hosted(facet) {
		t.Fatalf("a new Download did not host the model again: %+v", facet.Recipes)
	}
}

// A removal an earlier version recorded by the model's name keeps the
// model unhosted and its held files on disk byte for byte, over passes and
// for the record a second start reads.
func TestAnEarlierRemovalKeepsTheFile(t *testing.T) {
	h := newHeldPair(t)
	raw, err := json.Marshal([]modelHostRemoval{{Name: h.model, Store: "huggingface", Object: "sha256:aa"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.p.removedPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if facet := h.pass(t); h.hosted(facet) {
			t.Fatal("a model removed by an earlier version is hosted")
		}
	}
	// A second start reads the record from the same file.
	again := &runtimeProviders{removedPath: h.p.removedPath}
	if removed, _, err := again.modelHostRemovals(); err != nil || len(removed) != 1 {
		t.Fatalf("the second start's removals: %v %v", removed, err)
	}
	if facet := h.pass(t); h.hosted(facet) || !h.plainBodies(t) {
		t.Fatal("the held files did not stay as they were")
	}
}

// The runtime ends after a Remove wrote its removal record and before the
// registry took the edit. The model stays listed and its files stay; the
// person's next Remove completes it, and a later Host of the model clears
// the record.
func TestARemoveCutBeforeTheRegistryEditLeavesTheModelRemovable(t *testing.T) {
	h := newHeldPair(t)
	facet := h.pass(t)
	recipe := facet.Recipes[slices.IndexFunc(facet.Recipes, func(r registration.ModelRecipe) bool { return r.Model == h.model })]
	row, _ := programRegistrationNow(h.k.run.d, h.key)
	edited, err := cloneRegistrationSpec(row.Spec)
	if err != nil {
		t.Fatal(err)
	}
	cut := cloneProviderFacet(edited.Providers[0])
	cut.Recipes = slices.DeleteFunc(slices.Clone(cut.Recipes), func(r registration.ModelRecipe) bool { return r.Model == h.model })
	cut.Models = slices.DeleteFunc(slices.Clone(cut.Models), func(m registration.ScopedModel) bool { return m.Model == h.model })
	edited.Providers[0] = cut
	h.p.recordHostingEdit(t.Context(), registrationHosted(row.Spec), registrationHosted(*edited), recipeModels(row.Spec), recipeModels(*edited))
	if removed, _, err := h.p.modelHostRemovals(); err != nil || len(removed) == 0 {
		t.Fatalf("the first write left no record: %v %v", removed, err)
	}
	names := h.names(t)
	for range 2 {
		if facet := h.pass(t); !h.hosted(facet) {
			t.Fatalf("the model left the list without the person's edit: %+v", facet.Recipes)
		}
	}
	if now := h.names(t); !slices.Equal(now, names) || !h.plainBodies(t) {
		t.Fatalf("names %v, before %v; bodies kept %v", now, names, h.plainBodies(t))
	}
	h.remove(t)
	if facet := h.pass(t); h.hosted(facet) {
		t.Fatal("the person's next Remove did not take the model away")
	}
	if !h.plainBodies(t) {
		t.Fatal("the Remove took the model's bytes")
	}
	h.host(t, recipe)
	if removed, _, err := h.p.modelHostRemovals(); err != nil || len(removed) != 0 {
		t.Fatalf("the person's Host kept the record: %v %v", removed, err)
	}
	if facet := h.pass(t); !h.hosted(facet) {
		t.Fatalf("the model hosted again is not hosted: %+v", facet.Recipes)
	}
}

// links are the held names of the model's files that exist now.
func (h *heldPair) links(t *testing.T) []string {
	t.Helper()
	placer, _, ok := h.bed.packing.heldPlacing(h.p.heldFolder())
	if !ok {
		t.Fatal("the model store is closed")
	}
	var out []string
	for i, d := range h.digests {
		link := filepath.Join(placer.(heldPlaces).root, heldPlaceKey(d), h.offer.Files[i].Name)
		if _, err := os.Lstat(link); err == nil {
			out = append(out, link)
		}
	}
	return out
}

// The provider still holds the held names open after the person's Remove.
// No pass takes a file's bytes: each file keeps a name while the Storage
// page's removal stops at the open file. Once the provider lets go, the
// Storage page lists the files again and its removal leaves no name.
func TestAStorageRemovalWhileTheProviderHoldsTheLink(t *testing.T) {
	h := newHeldPair(t)
	if facet := h.pass(t); !h.hosted(facet) {
		t.Fatalf("the downloaded pair is not hosted: %+v", facet.Recipes)
	}
	links := h.links(t)
	if len(links) != 2 {
		t.Fatalf("held names: %q", links)
	}
	var open []*os.File
	for _, l := range links {
		f, err := os.Open(l)
		if err != nil {
			t.Fatal(err)
		}
		open = append(open, f)
	}
	closeAll := func() {
		for _, f := range open {
			f.Close()
		}
		open = nil
	}
	t.Cleanup(closeAll)
	h.remove(t)
	h.pass(t)
	store := h.bed.packing.modelStore()
	for _, d := range h.unheld(t) {
		o, err := store.Observe(t.Context(), d)
		if err != nil {
			t.Fatal(err)
		}
		//unchecked: the removal may stop at the open file; what it left is checked below
		_, _ = store.Remove(t.Context(), d, o.Binding, func() error { return nil })
	}
	for range 2 {
		h.pass(t)
	}
	for i, f := range open {
		body, err := io.ReadAll(f)
		if err != nil || !bytes.Equal(body, h.bodies[i]) {
			t.Fatalf("the open file %d does not read its bytes: %v", i, err)
		}
	}
	for i := range h.digests {
		named := slices.ContainsFunc(h.names(t), func(n string) bool { return filepath.Base(n) == h.offer.Files[i].Name || strings.Contains(n, heldPlaceKey(h.digests[i])) })
		if !named {
			t.Errorf("file %d has no name left while the provider holds it", i)
		}
	}
	closeAll()
	h.pass(t)
	if rows := h.unheld(t); len(rows) != 2 {
		t.Fatalf("the Storage page lists %v once the provider let go; want both files", rows)
	}
	h.storageRemove(t)
	h.pass(t)
	if names := h.names(t); len(names) != 0 {
		t.Fatalf("the Storage page's second removal left names: %q", names)
	}
}
