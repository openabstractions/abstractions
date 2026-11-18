package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	applications "github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	modelwire "github.com/openabstractions/abstraction-model/go/abstraction/model/api"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	router "github.com/openabstractions/abstraction-router/go"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// packageRootOffersFixture is a runtime reading one installation whose
// engines folder holds the package roots a test places, with the Panel's
// offer door bound to the registry directory.
type packageRootOffersFixture struct {
	d       *applicationDirectory
	p       *runtimeProviders
	tools   string
	caller  modelOfferCaller
	reports []string
}

func newPackageRootOffersFixture(t *testing.T) *packageRootOffersFixture {
	t.Helper()
	state := t.TempDir()
	f := &packageRootOffersFixture{d: registration1459Directory(t, state)}
	tools, declarations := newInstallationDir(t)
	f.tools = tools
	f.p = &runtimeProviders{installation: declarations, disabledPath: filepath.Join(state, "disabled.json"), hostBindings: &runtimeHostBindings{},
		report: func(err error) { f.reports = append(f.reports, err.Error()) }}
	f.p.hostBindings.current.Store(&hostBindingPublication{adopted: true, view: hostBindingView{}})
	f.p.readyRegistrationDirectory.Store(f.d)
	f.d.hostBindingOwner.Store(f.p)
	savedInstalled, savedFolders := installedEngineOffers, standingInstallFolders
	installedEngineOffers = func(context.Context) ([]product.EngineOffersFile, error) { return nil, nil }
	t.Cleanup(func() { installedEngineOffers, standingInstallFolders = savedInstalled, savedFolders })
	f.protected(true)
	f.caller = modelOfferCaller{subject: rights.Subject{Account: "owner", Program: registration1459Program("panel.exe")}, pid: 7, birth: 42}
	return f
}

// protected makes the installation folder one only an administrator
// writes, or one the person's programs write.
func (f *packageRootOffersFixture) protected(on bool) {
	tools := f.tools
	standingInstallFolders = func() []string {
		if on {
			return []string{tools}
		}
		return nil
	}
}

// placeRoot writes a package root named folder from a declaration and a
// models.json, with a program file of the declared name.
func (f *packageRootOffersFixture) placeRoot(t *testing.T, folder string, declaration, offers []byte) string {
	t.Helper()
	root := filepath.Join(f.tools, enginePackagesDir, folder)
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	var spec struct {
		Program string `json:"program"`
	}
	if err := json.Unmarshal(declaration, &spec); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{packageDeclarationFile: declaration, packageOffersFile: offers, spec.Program: []byte("MZ")} {
		if err := os.WriteFile(filepath.Join(root, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func (f *packageRootOffersFixture) rows(t *testing.T) []applications.ModelOfferRow {
	t.Helper()
	page := f.d.listModelOffers(t.Context(), f.caller, "")
	if page.Outcome != applications.OutcomePage {
		t.Fatalf("offers: %+v", page)
	}
	return page.Rows
}

// echoPoetRoot is the engine template's package with the name echo-poet,
// which no catalogue lists, offering one model.
func echoPoetRoot(t *testing.T) (declaration, offers []byte) {
	return echoPoetRootOf(t, "echo-poet")
}

func echoPoetRootOf(t *testing.T, engine string) (declaration, offers []byte) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "adopters", "engine-template", "manifest", packageDeclarationFile))
	if err != nil {
		t.Fatal(err)
	}
	declaration = []byte(strings.ReplaceAll(string(raw), "engine-template", "echo-poet"))
	offer := registration.ModelOffer{Model: "echo-poet-small", Title: "Echo Poet Small", Engine: engine, Modalities: []string{"chat"}, License: "MIT",
		Files: []registration.OfferFile{{Role: "weights", Name: "poems.txt",
			Artifact: fixtureProviderOffer("", "").Files[0].Artifact,
			Sources:  fixtureProviderOffer("", "https://example.invalid/poems.txt").Files[0].Sources}}}
	list := registration.ModelOffers{Offers: []registration.ModelOffer{offer}}
	return declaration, registration.EncodeModelOffers(&list)
}

// A package root from any maker offers its models.json as Download rows
// when only an administrator writes the folder it sits in. In a folder the
// person's programs write it offers nothing until its provider declares
// its offers. Removing the root removes its rows.
func TestPackageRootOffersListForAnyMaker(t *testing.T) {
	f := newPackageRootOffersFixture(t)
	// A kept provider of another program, which declares its offers later.
	_, holder := fixtureKeptOfferHolder(t, f.d, "echo-poet-declared")
	f.p.hostBindings.current.Store(&hostBindingPublication{adopted: true, view: hostBindingView{}})
	declaration, offers := echoPoetRoot(t)
	root := f.placeRoot(t, "echo-poet", declaration, offers)
	want := applications.ModelOfferRow{Provider: "echo-poet", Model: "echo-poet-small", Engine: "echo-poet", Title: "Echo Poet Small", TotalSize: 128}
	if rows := f.rows(t); len(rows) != 1 || rows[0] != want {
		t.Fatalf("rows of an administrator-only root: %+v (log %q)", rows, f.reports)
	}
	plan := f.d.readModelOfferPlan(t.Context(), f.caller, "echo-poet", "echo-poet-small", "echo-poet", t.Context().Err)
	if plan.Outcome != applications.OutcomePage || plan.Offer == nil {
		t.Fatalf("plan of a root's offer: %+v", plan)
	}
	submissions, err := installedOfferSubmissions(t.Context(), f.d.offerPlans[plan.Token], f.p.packageRootOffers(), nil)
	if err != nil || len(submissions) != 1 {
		t.Fatalf("the root's offer reaches Download as %d files: %v", len(submissions), err)
	}

	f.protected(false)
	if rows := f.rows(t); len(rows) != 0 {
		t.Fatalf("a root the person's programs write offers %+v before its provider declares them", rows)
	}
	// The provider's own declaration, the record DeclareOffers writes.
	fixtureSaveOffer(t, f.d, holder, "Declared by its provider")
	if rows := f.rows(t); len(rows) != 1 || rows[0].Provider != "echo-poet-declared" {
		t.Fatalf("rows after the provider declared its offers: %+v", rows)
	}

	f.protected(true)
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	if rows := f.rows(t); len(rows) != 1 || rows[0].Provider != "echo-poet-declared" {
		t.Fatalf("rows after the root left: %+v", rows)
	}
}

// A models.json written for a newer core, whose offer and resources carry
// fields this build does not know, still lists that offer.
func TestPackageRootOfferWithAFieldThisBuildDoesNotKnowLists(t *testing.T) {
	f := newPackageRootOffersFixture(t)
	declaration, offers := echoPoetRoot(t)
	newer := strings.Replace(string(offers), `"model":`, `"resources":{"base":0,"later_number":7},"later_field":"x","model":`, 1)
	if newer == string(offers) {
		t.Fatalf("the fixture offer has no model member: %s", offers)
	}
	f.placeRoot(t, "echo-poet", declaration, []byte(`{"later_list":[],`+newer[1:]))
	if rows := f.rows(t); len(rows) != 1 || rows[0].Model != "echo-poet-small" {
		t.Fatalf("rows of a newer models.json: %+v (log %q)", rows, f.reports)
	}
}

// An offer naming an engine its package declares nothing of leaves the
// list out with one log line; the package's declaration stays.
func TestPackageRootOffersOfAnotherEngineAreLeftOut(t *testing.T) {
	f := newPackageRootOffersFixture(t)
	declaration, offers := echoPoetRootOf(t, "llamacpp")
	f.placeRoot(t, "echo-poet", declaration, offers)
	if rows := f.rows(t); len(rows) != 0 {
		t.Fatalf("rows: %+v", rows)
	}
	if !strings.Contains(strings.Join(f.reports, "\n"), "echo-poet does not offer echo-poet-small") {
		t.Fatalf("log: %q", f.reports)
	}
	if !slices.ContainsFunc(f.p.installedDeclarations(nil), func(d providerFile) bool { return d.Declaration.Name == "echo-poet" }) {
		t.Fatal("the declaration left with its offers")
	}
}

// An offer whose source names a saved credential is left out with one log
// line; the package's other offer lists.
func TestPackageOfferNamingACredentialIsLeftOut(t *testing.T) {
	f := newPackageRootOffersFixture(t)
	declaration, offers := echoPoetRoot(t)
	list, err := registration.DecodeModelOffers(offers)
	if err != nil {
		t.Fatal(err)
	}
	gated := list.Offers[0]
	gated.Model, gated.Files = "echo-poet-gated", slices.Clone(gated.Files)
	gated.Files[0].Sources = slices.Clone(gated.Files[0].Sources)
	gated.Files[0].Sources[0].Credential = "hf-token"
	list.Offers = append(list.Offers, gated)
	f.placeRoot(t, "echo-poet", declaration, registration.EncodeModelOffers(list))
	var rows []applications.ModelOfferRow
	logged := captureStandardLog(t, func() { rows = f.rows(t) })
	if len(rows) != 1 || rows[0].Model != "echo-poet-small" {
		t.Fatalf("rows: %+v (log %q)", rows, logged)
	}
	if strings.Count(logged, "the offer of echo-poet-gated names a credential in a source and is left out") != 1 {
		t.Fatalf("log: %q", logged)
	}
}

// Our two packages' roots, as pack.py writes them, give the Download rows
// their models.json states, in (provider, model, engine) order.
func TestOurPackageRootsOfferTheirModels(t *testing.T) {
	f := newPackageRootOffersFixture(t)
	if rows := f.rows(t); len(rows) != 0 {
		t.Fatalf("rows before any root: %+v", rows)
	}
	var lines []string
	for _, id := range []string{"llamacpp", "sdcpp"} {
		dir := adopterPackageDir(id)
		declaration, err := os.ReadFile(filepath.Join(dir, packageDeclarationFile))
		if err != nil {
			t.Fatal(err)
		}
		offers, err := os.ReadFile(filepath.Join(dir, packageOffersFile))
		if err != nil {
			t.Fatal(err)
		}
		f.placeRoot(t, id, declaration, offers)
	}
	for _, row := range f.rows(t) {
		lines = append(lines, fmt.Sprintf("%s | %s | %s | %s | %d", row.Provider, row.Model, row.Engine, row.Title, row.TotalSize))
	}
	t.Logf("rows:\n%s", strings.Join(lines, "\n"))
	if len(lines) == 0 {
		t.Fatalf("our roots offer nothing (log %q)", f.reports)
	}
}

// An offer whose licence carries terms the person accepts gets no Download
// row, and Download refuses to plan it, for any maker's package.
func TestOfferWithTermsHasNoDownloadRow(t *testing.T) {
	f := newPackageRootOffersFixture(t)
	declaration, _ := echoPoetRoot(t)
	plain := fixtureProviderOffer("Plain", "https://example.invalid/plain")
	plain.Engine, plain.Model = "echo-poet", "echo-poet-plain"
	termed := plain
	termed.Model, termed.Title, termed.Terms = "echo-poet-termed", "Termed", "Echo Poet Use Policy"
	list := registration.ModelOffers{Offers: []registration.ModelOffer{plain, termed}}
	f.placeRoot(t, "echo-poet", declaration, registration.EncodeModelOffers(&list))
	if rows := f.rows(t); len(rows) != 1 || rows[0].Model != "echo-poet-plain" {
		t.Fatalf("rows: %+v", rows)
	}
	if plan := f.d.readModelOfferPlan(t.Context(), f.caller, "echo-poet", "echo-poet-termed", "echo-poet", t.Context().Err); plan.Outcome == applications.OutcomePage {
		t.Fatalf("an offer with terms was planned: %+v", plan)
	}
}

// ourRoots places our two packages' roots as pack.py writes them.
func (f *packageRootOffersFixture) ourRoots(t *testing.T) {
	t.Helper()
	for _, id := range []string{"llamacpp", "sdcpp"} {
		dir := adopterPackageDir(id)
		declaration, err := os.ReadFile(filepath.Join(dir, packageDeclarationFile))
		if err != nil {
			t.Fatal(err)
		}
		offers, err := os.ReadFile(filepath.Join(dir, packageOffersFile))
		if err != nil {
			t.Fatal(err)
		}
		f.placeRoot(t, id, declaration, offers)
	}
}

func rowModels(rows []applications.ModelOfferRow) []string {
	var out []string
	for _, row := range rows {
		out = append(out, row.Model)
	}
	return out
}

// A model the stores hold by every file's digest, under any name and in
// any store, gets no Download row. An offer this PC's model memory
// cannot run gets none either, as Setup's catalogue judges it.
func TestHeldOrUnfitOffersHaveNoDownloadRow(t *testing.T) {
	f := newPackageRootOffersFixture(t)
	f.ourRoots(t)
	offers := map[string]registration.ModelOffer{}
	for _, pkg := range f.p.packageRootOffers() {
		for _, offer := range pkg.offers {
			offers[offer.Model] = offer
		}
	}
	heldAs := func(store string, offer registration.ModelOffer) []router.HeldObject {
		var out []router.HeldObject
		for i, file := range offer.Files {
			out = append(out, router.HeldObject{Store: store, Names: []string{fmt.Sprintf("renamed-%d", i)}, Digest: file.Artifact.Digest, Evidence: content.EvidenceHashed})
		}
		return out
	}
	named := func(held []router.HeldObject) []router.HeldObject {
		for i := range held {
			held[i].Evidence = content.EvidenceNamed
		}
		return held
	}
	saved := offerHeldObjects
	t.Cleanup(func() { offerHeldObjects = saved })
	fresh := []string{"Qwen3.6-35B-A3B", "Qwen4-35B-A3B", "Qwen4-35B-A3B-Heretic", "Qwen4-35B-A3B-Q6_K", "user.Z-Image-Turbo", "fastwan2.2-ti2v-5b"}
	for _, c := range []struct {
		name string
		held []router.HeldObject
		want []string
	}{
		{"a fresh PC", nil, fresh},
		{"Setup hosted Qwen4 in OA's store", heldAs("models", offers["Qwen4-35B-A3B"]), slices.DeleteFunc(slices.Clone(fresh), func(m string) bool { return m == "Qwen4-35B-A3B" })},
		{"the same file on a NAS store", heldAs("nas-models", offers["Qwen4-35B-A3B"]), slices.DeleteFunc(slices.Clone(fresh), func(m string) bool { return m == "Qwen4-35B-A3B" })},
		{"0.9.0's picture set", heldAs("modelhost-sets", offers["user.Z-Image-Turbo"]), slices.DeleteFunc(slices.Clone(fresh), func(m string) bool { return m == "user.Z-Image-Turbo" })},
		{"one of the set's files alone", heldAs("modelhost-sets", offers["user.Z-Image-Turbo"])[:1], fresh},
		{"Qwen4 held by name alone", named(heldAs("models", offers["Qwen4-35B-A3B"])), fresh},
	} {
		offerHeldObjects = func(*runtimeProviders) []router.HeldObject { return c.held }
		if got := rowModels(f.rows(t)); !slices.Equal(got, c.want) {
			t.Errorf("%s: rows %q, want %q", c.name, got, c.want)
		}
	}
	offerHeldObjects = func(*runtimeProviders) []router.HeldObject { return nil }
	// 24 GiB of model memory: the chat models do not fit with their files,
	// base and cache at their own context, and the larger sets do not fit
	// by their files' size.
	pool := int64(24) << 30
	fit := func(context.Context) modelwire.FitResult {
		return modelwire.FitResult{Outcome: modelwire.FitOutcomeFitted, PoolBytes: pool}
	}
	f.d.offerFit.Store(&fit)
	if got, want := rowModels(f.rows(t)), []string{"user.Z-Image-Turbo", "fastwan2.2-ti2v-5b"}; !slices.Equal(got, want) {
		t.Errorf("rows within 24 GiB: %q, want %q", got, want)
	}
	if plan := f.d.readModelOfferPlan(t.Context(), f.caller, "modelhost", "Qwen4-35B-A3B-Q6_K", "llamacpp", t.Context().Err); plan.Outcome == applications.OutcomePage {
		t.Fatalf("an offer that does not fit was planned: %+v", plan)
	}
}

// keptEchoPoetHolder is a kept registration with one provider facet named
// facet that lists engine echo-poet, and saves its declared offer of
// echo-poet-small from source, with digest a byte repeated.
func keptEchoPoetHolder(t *testing.T, d *applicationDirectory, facet, source string, digest byte) {
	t.Helper()
	candidate := registry3Candidate(t, facet)
	candidate.Spec.Providers[0].Engines = []registration.EngineFact{{ID: "echo-poet", Name: "Echo Poet"}}
	holder := fixturePersistKeptOfferHolder(t, d, candidate, applicationV3Source{Program: candidate.Key, FileKey: "fixture-image-" + facet,
		Code: identity.Code{Trusted: true, Subject: "synthetic storage test provenance"}, Proof: identity.ProofBound})
	offer := fixtureProviderOffer("Declared by "+facet, source)
	offer.Model, offer.Engine = "echo-poet-small", "echo-poet"
	offer.Files[0].Artifact.Digest = "sha256:" + strings.Repeat(string(digest), 64)
	value := registration.ProviderOffers{Provider: facet, Offers: []registration.ModelOffer{offer}}
	if out := d.saveProviderOffers(t.Context(), holder, registration.EncodeProviderOffers(&value)); out.Outcome != registration.OutcomeApplied {
		t.Fatal(out)
	}
}

// Two packages that offer the same model on the same engine each keep
// their row, with their own provider, source and digest.
func TestSameModelFromTwoMakersKeepsBothRows(t *testing.T) {
	f := newPackageRootOffersFixture(t)
	keptEchoPoetHolder(t, f.d, "another-maker", "https://example.invalid/another", 'b')
	f.p.hostBindings.current.Store(&hostBindingPublication{adopted: true, view: hostBindingView{}})
	declaration, offers := echoPoetRoot(t)
	f.placeRoot(t, "echo-poet", declaration, offers)
	rows := f.rows(t)
	if len(rows) != 2 || rows[0].Provider != "another-maker" || rows[1].Provider != "echo-poet" {
		t.Fatalf("rows: %+v (log %q)", rows, f.reports)
	}
	for provider, want := range map[string]string{"another-maker": "https://example.invalid/another", "echo-poet": "https://example.invalid/poems.txt"} {
		plan := f.d.readModelOfferPlan(t.Context(), f.caller, provider, "echo-poet-small", "echo-poet", t.Context().Err)
		if plan.Outcome != applications.OutcomePage || plan.Offer == nil || plan.Offer.Files[0].Sources[0].Locator != want {
			t.Fatalf("the plan of %s: %+v", provider, plan)
		}
	}
}

// One provider's offer that its root's models.json and its DeclareOffers
// both give shows one row, the declared one.
func TestOneProvidersOfferFromTwoPlacesShowsOnce(t *testing.T) {
	f := newPackageRootOffersFixture(t)
	keptEchoPoetHolder(t, f.d, "echo-poet", "https://example.invalid/declared", 'a')
	f.p.hostBindings.current.Store(&hostBindingPublication{adopted: true, view: hostBindingView{}})
	declaration, offers := echoPoetRoot(t)
	f.placeRoot(t, "echo-poet", declaration, offers)
	rows := f.rows(t)
	if len(rows) != 1 || rows[0].Provider != "echo-poet" || rows[0].Title != "Declared by echo-poet" {
		t.Fatalf("rows: %+v (log %q)", rows, f.reports)
	}
}

// A list call reads a root's models.json again only after the file
// changed, and the changed offers show.
func TestPackageOffersAreReadAgainOnlyWhenChanged(t *testing.T) {
	f := newPackageRootOffersFixture(t)
	reads := 0
	saved := readOffersFile
	readOffersFile = func(path string) ([]byte, error) {
		reads++
		return saved(path)
	}
	t.Cleanup(func() { readOffersFile = saved })
	declaration, offers := echoPoetRoot(t)
	root := f.placeRoot(t, "echo-poet", declaration, offers)
	f.rows(t)
	f.rows(t)
	if reads != 1 {
		t.Fatalf("two list calls read models.json %d times", reads)
	}
	var list registration.ModelOffers
	if err := json.Unmarshal(offers, &list); err != nil {
		t.Fatal(err)
	}
	list.Offers[0].Title = "Echo Poet Small, second edition"
	if err := os.WriteFile(filepath.Join(root, packageOffersFile), registration.EncodeModelOffers(&list), 0o600); err != nil {
		t.Fatal(err)
	}
	if rows := f.rows(t); reads != 2 || len(rows) != 1 || rows[0].Title != list.Offers[0].Title {
		t.Fatalf("after the change: %d reads, rows %+v", reads, rows)
	}
}

// After the update from 0.9.0, a picture or video set its model host placed
// is served from the places record in its state folder, which no store
// holds. The stable-diffusion.cpp package's registration names the set,
// and its offer shows no Download row whether the provider runs, starts or
// is turned off. A recipe of the model whose file no store holds keeps the
// row.
func TestAServedOfferHasNoDownloadRow(t *testing.T) {
	f := newPackageRootOffersFixture(t)
	f.ourRoots(t)
	raw, err := os.ReadFile(filepath.Join("..", "adopters", "sdcpp", "manifest", packageDeclarationFile))
	if err != nil {
		t.Fatal(err)
	}
	shipped, err := registration.DecodeRegistrationSpec(raw)
	if err != nil {
		t.Fatal(err)
	}
	sd := registry3Candidate(t, "sdcpp-provider")
	sd.Spec.Providers = shipped.Providers
	for i := range sd.Spec.Providers {
		facet := &sd.Spec.Providers[i]
		switch facet.Name {
		case "modelhost-video":
			facet.Models = []registration.ScopedModel{{Modality: "video", Model: "fastwan2.2-ti2v-5b"}}
		case "modelhost-media":
			facet.Models = []registration.ScopedModel{{Modality: "image", Model: "user.Z-Image-Turbo"}}
			facet.Recipes = []registration.ModelRecipe{{Model: "user.Z-Image-Turbo", Engine: facet.Engines[0].ID, Modalities: []string{"image"},
				Objects: []registration.RecipeObject{{Role: "weights", Digest: "sha256:" + strings.Repeat("a", 64)}}}}
		}
	}
	fixturePersistKeptOfferHolder(t, f.d, sd, applicationV3Source{Program: sd.Key, FileKey: "fixture-image-sd",
		Code: identity.Code{Trusted: true, Subject: "synthetic storage test provenance"}, Proof: identity.ProofBound})
	f.p.hostBindings.current.Store(&hostBindingPublication{adopted: true, view: hostBindingView{}})
	for _, state := range []string{"not running", "turned off"} {
		if state == "turned off" {
			if err := os.WriteFile(f.p.disabledPath, []byte(`["modelhost-media","modelhost-video"]`), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		got := rowModels(f.rows(t))
		if slices.Contains(got, "fastwan2.2-ti2v-5b") {
			t.Errorf("%s: the placed video set has a Download row: %q", state, got)
		}
		if !slices.Contains(got, "user.Z-Image-Turbo") {
			t.Errorf("%s: the set whose recipe holds no file lost its Download row: %q", state, got)
		}
	}
}

// adopterPackageDir is the folder of an adopter's package files: manifest,
// or provider/package in the earlier layout.
func adopterPackageDir(id string) string {
	dir := filepath.Join("..", "adopters", id, "manifest")
	if _, err := os.Stat(dir); err != nil {
		return filepath.Join("..", "adopters", id, "provider", "package")
	}
	return dir
}
