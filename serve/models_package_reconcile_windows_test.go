package main

import (
	"bytes"
	"encoding/binary"
	"context"
	"fmt"
	"io"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-storage-over-local-stores/go/source"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
)

// After the update from 0.9.0 the package that took the kept model host
// over keeps automatic hosting: a GGUF that appears in a store is hosted, a
// model the person removed under 0.9.0 stays away, and the kept model stays,
// with no question.
func TestPackageHostsANewModelAfterTheUpdateFrom090(t *testing.T) {
	k, program := takeoverFixture(t)
	p := k.registry.providers
	// 0.9.0's removals record: the person removed qwen3-gone.
	if err := p.recordModelHostEdit(t.Context(), []hostedModel{{Name: "qwen3-gone", Store: "huggingface", Object: "sha256:bb"}}, nil); err != nil {
		t.Fatal(err)
	}
	if !p.takePackageNamesOver(t.Context()) {
		t.Fatal("the package did not take the model host over")
	}
	key := identity.NormalizeSubjectProgram(program)
	before, ok := programRegistrationNow(k.run.d, key)
	if !ok {
		t.Fatal("no registration at the package's program")
	}
	composed := storageservice.ComposedInventory{Stores: readStores("huggingface", "store"), Manifests: []content.ManifestHolders{
		heldGGUF("store", "object", "sha256:11", map[string]string{"family": "m"}),
		heldGGUF("huggingface", "sha256:aa", "sha256:aa", map[string]string{"family": "qwen2.5-0.5b"}),
		heldGGUF("huggingface", "sha256:bb", "sha256:bb", map[string]string{"family": "qwen3-gone"}),
	}}
	idle := func(string, string) bool { return false }
	if wrote, err := p.reconcileModelHost(t.Context(), composed, idle); err != nil || wrote == "" {
		t.Fatalf("reconcile: %q %v", wrote, err)
	}
	after, ok := programRegistrationNow(k.run.d, key)
	if !ok || after.State != registration.StateEnabled || len(after.Spec.Providers) != 1 {
		t.Fatalf("the package's registration after the reconcile: %+v", after)
	}
	hosted := names(packageFacetHosted(after.Spec.Providers[0]))
	for _, want := range []string{"qwen2.5-0.5b=huggingface/sha256:aa", "m=store/object"} {
		if !slices.Contains(hosted, want) {
			t.Fatalf("the package hosts %v; %s is missing", hosted, want)
		}
	}
	if slices.ContainsFunc(hosted, func(h string) bool { return h == "qwen3-gone=huggingface/sha256:bb" }) {
		t.Fatalf("the model removed under 0.9.0 came back: %v", hosted)
	}
	if after.Revision == before.Revision {
		t.Fatal("the reconcile wrote no revision")
	}
	if !k.run.d.lock(t.Context()) {
		t.Fatal("directory lock")
	}
	approval := k.run.d.v3.programApprovals[key]
	k.run.d.unlock()
	if approval.Pending {
		t.Fatalf("automatic hosting asked a question: %+v", approval)
	}
	if wrote, err := p.reconcileModelHost(t.Context(), composed, idle); err != nil || wrote != "" {
		t.Fatalf("an unchanged inventory rewrote the package: %q %v", wrote, err)
	}
}

// takenOverPackage is takeoverFixture after the takeover: the package's
// registration key and an inventory that holds the kept model and a new one.
func takenOverPackage(t *testing.T) (*keptModelHost, string, storageservice.ComposedInventory) {
	t.Helper()
	k, program := takeoverFixture(t)
	if !k.registry.providers.takePackageNamesOver(t.Context()) {
		t.Fatal("the package did not take the model host over")
	}
	// The test stands for the person's own command, compared as the
	// runtime compares its operators: by file identity, so an 8.3
	// spelling of the test's folder names the same program.
	self := testProgram(t)
	k.registry.providers.operatorCaller = func(program string) bool { return identity.SameSubjectProgram(program, self) }
	composed := storageservice.ComposedInventory{Stores: readStores("huggingface", "store"), Manifests: []content.ManifestHolders{
		heldGGUF("store", "object", "sha256:11", map[string]string{"family": "m"}),
		heldGGUF("huggingface", "sha256:aa", "sha256:aa", map[string]string{"family": "qwen2.5-0.5b"}),
	}}
	return k, identity.NormalizeSubjectProgram(program), composed
}

// The person's own unhost through the command stands over automatic
// hosting: the next reconcile leaves the model out though the store still
// holds it.
func TestPackageKeepsThePersonsUnhost(t *testing.T) {
	k, key, composed := takenOverPackage(t)
	records, err := readAllRegistrations(t.Context(), k.native)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if found, err := unhostFromPackage(t.Context(), k.native, records, "models unhost", "store", "object", &out); !found || err != nil {
		t.Fatalf("unhost: %v %v %s", found, err, out.String())
	}
	if _, err := k.registry.providers.reconcileModelHost(t.Context(), composed, func(string, string) bool { return false }); err != nil {
		t.Fatal(err)
	}
	row, _ := programRegistrationNow(k.run.d, key)
	hosted := names(registrationHosted(row.Spec))
	if slices.Contains(hosted, "m=store/object") || !slices.Contains(hosted, "qwen2.5-0.5b=huggingface/sha256:aa") {
		t.Fatalf("after the person's unhost the package hosts %v", hosted)
	}
}

// A package the person switched off gets no automatic edit, and nothing is
// removed from its record.
func TestASwitchedOffPackageGetsNoAutomaticHosting(t *testing.T) {
	k, key, composed := takenOverPackage(t)
	p := k.registry.providers
	if err := p.setDisabledObserved(t.Context(), modelHostName, true, nil, nil); err != nil {
		t.Fatal(err)
	}
	before, _ := programRegistrationNow(k.run.d, key)
	composed.Manifests = composed.Manifests[1:] // the kept model's file left its store
	if wrote, err := p.reconcileModelHost(t.Context(), composed, func(string, string) bool { return false }); err != nil || wrote != "" {
		t.Fatalf("a switched-off package was rewritten: %q %v", wrote, err)
	}
	if after, _ := programRegistrationNow(k.run.d, key); after.Revision != before.Revision {
		t.Fatalf("a switched-off package's record changed: %s then %s", before.Revision, after.Revision)
	}
}

// reconcileLog runs one reconcile and answers what it wrote and logged.
func reconcileLog(t *testing.T, k *keptModelHost, composed storageservice.ComposedInventory) (string, string) {
	t.Helper()
	var logged bytes.Buffer
	saved := log.Writer()
	log.SetOutput(&logged)
	defer log.SetOutput(saved)
	wrote, err := k.registry.providers.reconcileModelHost(t.Context(), composed, func(string, string) bool { return false })
	if err != nil {
		t.Fatalf("reconcile: %v (log: %s)", err, logged.String())
	}
	return wrote, logged.String()
}

// More chat models than one registration may hold: the package hosts as
// many as the contract allows, keeps every model it hosted, and one log line
// says how many were left out.
func TestPackageHostsTheModelsThatFitItsRegistration(t *testing.T) {
	k, key, composed := takenOverPackage(t)
	for i := range 80 {
		id := fmt.Sprintf("sha256:%064x", i+1)
		composed.Manifests = append(composed.Manifests, heldGGUF("huggingface", id, id, map[string]string{"family": fmt.Sprintf("family-%02d", i)}))
	}
	wrote, logged := reconcileLog(t, k, composed)
	if wrote == "" {
		t.Fatal("the reconcile hosted nothing")
	}
	row, _ := programRegistrationNow(k.run.d, key)
	hosted := names(registrationHosted(row.Spec))
	if !slices.Contains(hosted, "m=store/object") {
		t.Fatalf("the model hosted before the reconcile is gone: %v", hosted)
	}
	if len(hosted) < 2 || len(hosted) >= 82 {
		t.Fatalf("the package hosts %d models", len(hosted))
	}
	left := 82 - len(hosted)
	if !strings.Contains(logged, fmt.Sprintf("%d chat models in the stores are left out", left)) {
		t.Fatalf("the log does not name the %d models left out: %s", left, logged)
	}
	if wrote, _ := reconcileLog(t, k, composed); wrote != "" {
		t.Fatalf("a full registration was rewritten: %s", wrote)
	}
}

// placeStrangerPackage installs a second engine package that takes added
// chat models and hosts none.
func placeStrangerPackage(t *testing.T, k *keptModelHost, key string) {
	t.Helper()
	p := k.registry.providers
	row, ok := programRegistrationNow(k.run.d, key)
	if !ok || len(row.Spec.Providers) != 1 {
		t.Fatalf("our package's registration: %+v", row)
	}
	facet := cloneProviderFacet(row.Spec.Providers[0])
	tools := filepath.Dir(p.installation)
	root := filepath.Join(tools, enginePackagesDir, "acme")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(root, "acme-provider.exe")
	copyProgram(t, filepath.Join(tools, enginePackagesDir, "llamacpp", "llamacpp-provider.exe"), program)
	facet.Name = "acme-chat"
	facet.Recipes, facet.Models = nil, nil
	facet.Arguments = slices.DeleteFunc(slices.Clone(facet.Arguments), func(a string) bool { return strings.HasPrefix(a, "--model=") })
	for i := 0; i < len(facet.Arguments); i++ {
		if facet.Arguments[i] == "--model" && i+1 < len(facet.Arguments) {
			facet.Arguments = slices.Delete(facet.Arguments, i, i+2)
			i--
		}
	}
	spec := registration.RegistrationSpec{Program: "acme-provider.exe", Providers: []registration.ProviderFacet{facet}}
	raw, err := registrationEncoded(registration.EncodeRegistrationSpec, &spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, packageDeclarationFile), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	writeGGUFPartManifest(t, root)
	ourImage := standingPackageImage
	standingPackageImage = func(candidate string, protected bool) bool {
		return identity.SamePathName(candidate, program) || ourImage(candidate, protected)
	}
	if err := p.adoptAtStartup(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// strangerHosted is what the stranger's package hosts.
func strangerHosted(t *testing.T, k *keptModelHost) []string {
	t.Helper()
	rows, _, _, _, _, err := k.run.d.programRegistrations(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	facet := registration.FacetReference{Kind: registration.FacetKindProvider, Name: "acme-chat"}
	i := slices.IndexFunc(rows, func(row registration.Registration) bool { return registrationHasFacet(row.Spec, facet) })
	if i < 0 {
		t.Fatal("the stranger's package did not register")
	}
	return names(registrationHosted(rows[i].Spec))
}

// With a stranger's package installed beside ours, the package that already
// hosts models keeps automatic hosting and the stranger's gets none.
func TestThePackageThatHostsModelsKeepsAutomaticHosting(t *testing.T) {
	k, key, composed := takenOverPackage(t)
	placeStrangerPackage(t, k, key)
	if wrote, logged := reconcileLog(t, k, composed); wrote == "" {
		t.Fatalf("the hosting package got no new model: %s", logged)
	}
	row, _ := programRegistrationNow(k.run.d, key)
	if hosted := names(registrationHosted(row.Spec)); !slices.Contains(hosted, "qwen2.5-0.5b=huggingface/sha256:aa") {
		t.Fatalf("our package hosts %v", hosted)
	}
	if hosted := strangerHosted(t, k); len(hosted) != 0 {
		t.Fatalf("the stranger's package was given models: %v", hosted)
	}
}

// With no package or several hosting models, automatic hosting edits none
// of them and one log line says so.
func TestNoPackageIsEditedWhileTheHostingOneIsUnclear(t *testing.T) {
	k, key, composed := takenOverPackage(t)
	records, err := readAllRegistrations(t.Context(), k.native)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if found, err := unhostFromPackage(t.Context(), k.native, records, "models unhost", "store", "object", &out); !found || err != nil {
		t.Fatalf("unhost: %v %v %s", found, err, out.String())
	}
	placeStrangerPackage(t, k, key)
	before, _ := programRegistrationNow(k.run.d, key)
	wrote, logged := reconcileLog(t, k, composed)
	if wrote != "" {
		t.Fatalf("a package was edited: %s", wrote)
	}
	if !strings.Contains(logged, "automatic hosting edits none of them") {
		t.Fatalf("no log line names the unclear target: %s", logged)
	}
	if after, _ := programRegistrationNow(k.run.d, key); after.Revision != before.Revision {
		t.Fatal("our package's record changed")
	}
	if hosted := strangerHosted(t, k); len(hosted) != 0 {
		t.Fatalf("the stranger's package was given models: %v", hosted)
	}
}

// setPackageHosted makes the taken-over package host exactly models, as an
// earlier version's line or the person's `models host` left them.
func setPackageHosted(t *testing.T, k *keptModelHost, key string, models ...hostedModel) {
	t.Helper()
	editPackageFacet(t, k, key, func(facet *registration.ProviderFacet) {
		for _, m := range models {
			hostModelInFacet(facet, facet.Engines[0].ID, m.Name, recipeObjects(m, "model")...)
		}
	})
}

// editPackageFacet empties what the taken-over package hosts, then lets
// edit write the facet.
func editPackageFacet(t *testing.T, k *keptModelHost, key string, edit func(*registration.ProviderFacet)) {
	t.Helper()
	out := k.run.d.editProgramRegistration(t.Context(), func(s *applicationV3Registrations, entries map[string]applicationV3Registration) (registration.Change, error) {
		record, ok := s.programRecord(key)
		if !ok {
			t.Fatal("no registration at the package's program")
		}
		spec, err := s.programSpec(t.Context(), key, entries)
		if err != nil {
			return registration.Change{}, err
		}
		facet := cloneProviderFacet(spec.Providers[0])
		for _, m := range packageFacetHosted(facet) {
			for unhostObjectFromFacet(&facet, m.Store, m.Object) {
			}
		}
		edit(&facet)
		edited, err := cloneRegistrationSpec(spec)
		if err != nil {
			return registration.Change{}, err
		}
		edited.Providers[0] = facet
		revision, err := applicationToken()
		if err != nil {
			return registration.Change{}, err
		}
		s.programs, s.legacyPrograms = maps.Clone(s.programs), maps.Clone(s.legacyPrograms)
		if approval, ok := s.programApprovals[key]; ok && approval.Revision == record.Revision {
			s.programApprovals = maps.Clone(s.programApprovals)
			approval.Revision = revision
			s.programApprovals[key] = approval
		}
		record.Revision = revision
		s.keepProgramShape(key, record, *edited)
		return registration.Change{Outcome: registration.OutcomeApplied}, nil
	})
	if out.Outcome != registration.OutcomeApplied {
		t.Fatalf("editing the package: %+v", out)
	}
}

// packageHostedNow is what the package at key hosts.
func packageHostedNow(t *testing.T, k *keptModelHost, key string) []string {
	t.Helper()
	row, ok := programRegistrationNow(k.run.d, key)
	if !ok || len(row.Spec.Providers) != 1 {
		t.Fatalf("the package's registration: %+v", row)
	}
	out := names(packageFacetHosted(row.Spec.Providers[0]))
	slices.Sort(out)
	return out
}

// The reconcile waits while the package holds its card, writes the models
// the inventory asks for, and writes nothing when the inventory asks for what
// is hosted.
func TestPackageReconcileWaitsForTheCardAndWritesOnce(t *testing.T) {
	k, key, composed := takenOverPackage(t)
	p := k.registry.providers
	before := packageHostedNow(t, k, key)
	if wrote, err := p.reconcileModelHost(t.Context(), composed, func(string, string) bool { return true }); err != nil || wrote != "" {
		t.Fatalf("a package holding its card was rewritten: %q %v", wrote, err)
	}
	if got := packageHostedNow(t, k, key); !slices.Equal(got, before) {
		t.Fatalf("hosted %v while the card was held, before %v", got, before)
	}
	idle := func(string, string) bool { return false }
	if wrote, err := p.reconcileModelHost(t.Context(), composed, idle); err != nil || wrote == "" {
		t.Fatalf("reconcile: %q %v", wrote, err)
	}
	if got, want := packageHostedNow(t, k, key), []string{"m=store/object", "qwen2.5-0.5b=huggingface/sha256:aa"}; !slices.Equal(got, want) {
		t.Fatalf("hosted %v, want %v", got, want)
	}
	if wrote, err := p.reconcileModelHost(t.Context(), composed, idle); err != nil || wrote != "" {
		t.Fatalf("an unchanged inventory rewrote the package: %q %v", wrote, err)
	}
}

// A digest-named entry beside a plain entry for its object is dropped, and
// a digest-named entry alone takes its descriptor's family; the repair
// records no removal.
func TestPackageReconcileRepairsDigestNamedEntries(t *testing.T) {
	const digest = "55983c5a75a1ab969824077b3bb3de4146e82a9234072b48ad4e8f92ad3fe9f1.gguf"
	for _, c := range []struct {
		name   string
		hosted []hostedModel
	}{
		{"beside a plain entry", []hostedModel{
			{Name: digest, Store: "oa-chat-1", Object: "sha256:945b"},
			{Name: "qwen3.6-35b-a3b", Store: "oa-chat-1", Object: "sha256:945b"},
			{Name: "smollm2-135m", Store: "huggingface", Object: "sha256:69ae"},
		}},
		{"alone", []hostedModel{
			{Name: digest, Store: "oa-chat-1", Object: "sha256:945b"},
			{Name: "smollm2-135m", Store: "huggingface", Object: "sha256:69ae"},
		}},
		{"alone with a content pin", []hostedModel{
			{Name: digest, Store: "oa-chat-1", Object: "sha256:945b", Content: "sha256:" + strings.TrimSuffix(digest, ".gguf") + ":1"},
			{Name: "smollm2-135m", Store: "huggingface", Object: "sha256:69ae"},
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			k, key, _ := takenOverPackage(t)
			p := k.registry.providers
			setPackageHosted(t, k, key, c.hosted...)
			setupCopy := heldGGUF("oa-chat-1", "sha256:945b", "sha256:945b", map[string]string{"family": "qwen3.6-35b-a3b", "architecture": "qwen35moe"})
			setupCopy.Manifest.Names = []content.Name{{Scheme: "oa-chat-1", Name: digest}}
			composed := storageservice.ComposedInventory{Stores: readStores("huggingface", "oa-chat-1"), Manifests: []content.ManifestHolders{
				setupCopy,
				heldGGUF("huggingface", "sha256:69ae", "sha256:69ae", map[string]string{"family": "smollm2-135m"}),
			}}
			idle := func(string, string) bool { return false }
			if wrote, err := p.reconcileModelHost(t.Context(), composed, idle); err != nil || wrote == "" {
				t.Fatalf("reconcile: %q %v", wrote, err)
			}
			if got, want := packageHostedNow(t, k, key), []string{"qwen3.6-35b-a3b=oa-chat-1/sha256:945b", "smollm2-135m=huggingface/sha256:69ae"}; !slices.Equal(got, want) {
				t.Fatalf("hosted %v, want %v", got, want)
			}
			row, _ := programRegistrationNow(k.run.d, key)
			if slices.ContainsFunc(row.Spec.Providers[0].Models, func(m registration.ScopedModel) bool { return digestModelName.MatchString(m.Model) }) {
				t.Errorf("the package's models still name a digest: %v", row.Spec.Providers[0].Models)
			}
			if wrote, err := p.reconcileModelHost(t.Context(), composed, idle); err != nil || wrote != "" {
				t.Fatalf("a repaired package was rewritten: %q %v", wrote, err)
			}
			if removed, _, err := p.modelHostRemovals(); err != nil || len(removed) != 0 {
				t.Fatalf("the repair recorded removals %v (%v)", removed, err)
			}
		})
	}
}

// An entry hosted under the object's file name is bound to the manifest id
// under the person's name; no digest-named entry takes its place.
func TestPackageReconcileBindsAFileNamedEntryToItsManifestID(t *testing.T) {
	k, key, _ := takenOverPackage(t)
	p := k.registry.providers
	setPackageHosted(t, k, key, hostedModel{Name: "qwen3.6-35b-a3b", Store: ggufFixtureStore, Object: ggufFixtureFile})
	page, _ := fixtureGGUFInventory{}.Snapshot("", 0)
	composed := storageservice.ComposedInventory{Stores: page.Stores, Manifests: page.Manifests}
	idle := func(string, string) bool { return false }
	wrote, err := p.reconcileModelHost(t.Context(), composed, idle)
	if err != nil || !strings.Contains(wrote, "rebound [qwen3.6-35b-a3b]") || strings.Contains(wrote, ggufFixtureDigest) {
		t.Fatalf("reconcile: %q %v", wrote, err)
	}
	if got, want := packageHostedNow(t, k, key), []string{hostedModel{Name: "qwen3.6-35b-a3b", Store: ggufFixtureStore, Object: ggufFixtureID}.argument()}; !slices.Equal(got, want) {
		t.Fatalf("hosted %v, want %v", got, want)
	}
	if wrote, err := p.reconcileModelHost(t.Context(), composed, idle); err != nil || wrote != "" {
		t.Fatalf("the bound entry was rewritten: %q %v", wrote, err)
	}
}

// The reconcile changes only what the package hosts: config keys, engines,
// activation, services, resources and the kept recipe stay, the package
// asks no question, and model_context stays designated to its program.
func TestPackageReconcileKeepsTheFacetAndItsDesignation(t *testing.T) {
	k, key, composed := takenOverPackage(t)
	row, _ := programRegistrationNow(k.run.d, key)
	kept := cloneProviderFacet(row.Spec.Providers[0])
	designations := func() int {
		rows, err := k.run.d.providerConfigCandidates(t.Context(), row.Spec.Program, "model_context")
		if err != nil {
			t.Fatal(err)
		}
		return len(rows)
	}
	before := designations()
	if wrote, err := k.registry.providers.reconcileModelHost(t.Context(), composed, func(string, string) bool { return false }); err != nil || wrote == "" {
		t.Fatalf("reconcile: %q %v", wrote, err)
	}
	after, _ := programRegistrationNow(k.run.d, key)
	facet := after.Spec.Providers[0]
	if !slices.Equal(facet.ConfigKeys, kept.ConfigKeys) || !slices.Equal(facet.Engines, kept.Engines) || facet.Activation != kept.Activation ||
		!slices.Equal(facet.Services, kept.Services) || !slices.Equal(facet.Resources, kept.Resources) {
		t.Fatalf("the reconcile changed more than the hosted models:\nkept %+v\nnow  %+v", kept, facet)
	}
	for _, r := range kept.Recipes {
		if !slices.ContainsFunc(facet.Recipes, func(o registration.ModelRecipe) bool { return recipeEqual(o, r) }) {
			t.Fatalf("the kept recipe %s did not survive: %+v", r.Model, facet.Recipes)
		}
	}
	if !k.run.d.lock(t.Context()) {
		t.Fatal("directory lock")
	}
	approval := k.run.d.v3.programApprovals[key]
	k.run.d.unlock()
	if approval.Pending {
		t.Fatal("the reconcile asked a question")
	}
	if got := designations(); got != before {
		t.Fatalf("model_context designations %d after the reconcile, %d before", got, before)
	}
}

// ninetyZeroPair hosts qwen and gemma as 0.9.0's line carries them: qwen's
// --model word with its --model-content pin, gemma's word alone.
func ninetyZeroPair(t *testing.T, k *keptModelHost, key string, extra ...string) {
	t.Helper()
	editPackageFacet(t, k, key, func(facet *registration.ProviderFacet) {
		facet.Arguments = append(facet.Arguments, "--model", "qwen=models/obj-qwen", "--model-content", "models/obj-qwen=sha256:aa",
			"--model", "gemma=models/obj-gemma")
		facet.Arguments = append(facet.Arguments, extra...)
		facet.Models = append(facet.Models, registration.ScopedModel{Modality: "chat", Model: "qwen"}, registration.ScopedModel{Modality: "chat", Model: "gemma"})
	})
}

// unboundPins are the --model-content words of the package's line whose
// object no --model word names, which the model server refuses at start.
func unboundPins(t *testing.T, k *keptModelHost, key string) []string {
	t.Helper()
	row, _ := programRegistrationNow(k.run.d, key)
	args := row.Spec.Providers[0].Arguments
	named, pinned := map[string]bool{}, []string{}
	for i, a := range args {
		value, next := "", i+1 < len(args)
		switch {
		case a == "--model" && next:
			_, value, _ = strings.Cut(args[i+1], "=")
			named[value] = true
		case strings.HasPrefix(a, "--model="):
			_, value, _ = strings.Cut(strings.TrimPrefix(a, "--model="), "=")
			named[value] = true
		case a == "--model-content" && next:
			value, _, _ = strings.Cut(args[i+1], "=")
			pinned = append(pinned, value)
		case strings.HasPrefix(a, "--model-content="):
			value, _, _ = strings.Cut(strings.TrimPrefix(a, "--model-content="), "=")
			pinned = append(pinned, value)
		}
	}
	if slices.ContainsFunc(pinned, func(o string) bool { return !named[o] }) {
		return args
	}
	return nil
}

func pairInventory() storageservice.ComposedInventory {
	return storageservice.ComposedInventory{Stores: readStores("models"), Manifests: []content.ManifestHolders{
		heldGGUF("models", "obj-gemma", "sha256:bb", map[string]string{"family": "gemma"}),
	}}
}

// A pinned model whose file left its store goes with its pin, and the
// other model stays on a line the model server starts.
func TestAGoneModelTakesItsContentPinAlong(t *testing.T) {
	k, key, _ := takenOverPackage(t)
	ninetyZeroPair(t, k, key)
	if wrote, logged := reconcileLog(t, k, pairInventory()); wrote == "" {
		t.Fatalf("the reconcile wrote nothing: %s", logged)
	}
	if line := unboundPins(t, k, key); line != nil {
		t.Fatalf("the line pins an object it no longer hosts: %q", line)
	}
	if hosted := packageHostedNow(t, k, key); !slices.Contains(hosted, "gemma=models/obj-gemma") || slices.Contains(hosted, "qwen=models/obj-qwen") {
		t.Fatalf("hosted %v", hosted)
	}
}

// The person's unhost of a pinned model removes its pin as well.
func TestUnhostTakesTheContentPinAlong(t *testing.T) {
	k, key, _ := takenOverPackage(t)
	ninetyZeroPair(t, k, key)
	records, err := readAllRegistrations(t.Context(), k.native)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if found, err := unhostFromPackage(t.Context(), k.native, records, "models unhost", "models", "obj-qwen", &out); !found || err != nil {
		t.Fatalf("unhost: %v %v %s", found, err, out.String())
	}
	if line := unboundPins(t, k, key); line != nil {
		t.Fatalf("the line pins an object it no longer hosts: %q", line)
	}
}

// A line that already pins an object no --model word names is repaired by
// the next reconcile, with one log line.
func TestAnUnboundContentPinIsRepaired(t *testing.T) {
	k, key, _ := takenOverPackage(t)
	ninetyZeroPair(t, k, key, "--model-content=models/obj-gone=sha256:cc")
	composed := pairInventory()
	composed.Manifests = append(composed.Manifests, heldGGUF("models", "obj-qwen", "sha256:aa", map[string]string{"family": "qwen"}))
	wrote, logged := reconcileLog(t, k, composed)
	if wrote == "" || !strings.Contains(logged, "1 content pins") {
		t.Fatalf("the unbound pin was not repaired: %q %s", wrote, logged)
	}
	if line := unboundPins(t, k, key); line != nil {
		t.Fatalf("the line still pins an object it does not host: %q", line)
	}
	row, _ := programRegistrationNow(k.run.d, key)
	if !slices.Contains(row.Spec.Providers[0].Arguments, "models/obj-qwen=sha256:aa") {
		t.Fatalf("the bound pin went too: %q", row.Spec.Providers[0].Arguments)
	}
}

// With two packages that both host models, automatic hosting edits neither
// and one log line says so.
func TestNoPackageIsEditedWhileSeveralHostModels(t *testing.T) {
	k, key, composed := takenOverPackage(t)
	placeStrangerPackage(t, k, key)
	tools := filepath.Dir(k.registry.providers.installation)
	stranger := identity.NormalizeSubjectProgram(filepath.Join(tools, enginePackagesDir, "acme", "acme-provider.exe"))
	editPackageFacet(t, k, stranger, func(facet *registration.ProviderFacet) {
		hostModelInFacet(facet, facet.Engines[0].ID, "acme-model", registration.RecipeObject{Role: "model", Store: "store", Object: "acme-object"})
	})
	before, _ := programRegistrationNow(k.run.d, key)
	strangerBefore, _ := programRegistrationNow(k.run.d, stranger)
	wrote, logged := reconcileLog(t, k, composed)
	if wrote != "" || !strings.Contains(logged, "2 installed packages take added chat models and 2 of them host models") {
		t.Fatalf("wrote %q, log: %s", wrote, logged)
	}
	if after, _ := programRegistrationNow(k.run.d, key); after.Revision != before.Revision {
		t.Fatal("our package's record changed")
	}
	if after, _ := programRegistrationNow(k.run.d, stranger); after.Revision != strangerBefore.Revision {
		t.Fatal("the stranger's record changed")
	}
}

// An added GGUF goes only to a package whose one required part reads GGUF,
// under that part's role. A package whose part reads txt takes nothing.
func TestAddedFileGoesOnlyToAPartThatReadsIt(t *testing.T) {
	k, program := takeoverFixture(t)
	p := k.registry.providers
	if !p.takePackageNamesOver(t.Context()) {
		t.Fatal("the package did not take the model host over")
	}
	key := identity.NormalizeSubjectProgram(program)
	composed := storageservice.ComposedInventory{Stores: readStores("huggingface", "store"), Manifests: []content.ManifestHolders{
		heldGGUF("store", "object", "sha256:11", map[string]string{"family": "m"}),
		heldGGUF("huggingface", "sha256:aa", "sha256:aa", map[string]string{"family": "qwen2.5-0.5b"}),
	}}
	idle := func(string, string) bool { return false }
	manifest := filepath.Join(filepath.Dir(program), enginePackageManifest)
	ours, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Replace(string(ours), `"formats": [
        "gguf"
      ],
      "required": true`, `"formats": [
        "txt"
      ],
      "required": true`, 1)
	if text == string(ours) {
		t.Fatal("the fixture manifest has no required GGUF part to change")
	}
	if err := os.WriteFile(manifest, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	before, _ := programRegistrationNow(k.run.d, key)
	if wrote, err := p.reconcileModelHost(t.Context(), composed, idle); err != nil || wrote != "" {
		t.Fatalf("a package that reads txt took a GGUF: %q %v", wrote, err)
	}
	if after, _ := programRegistrationNow(k.run.d, key); after.Revision != before.Revision {
		t.Fatalf("the package's registration changed: %+v", after.Spec.Providers)
	}
	if err := os.WriteFile(manifest, ours, 0o600); err != nil {
		t.Fatal(err)
	}
	if wrote, err := p.reconcileModelHost(t.Context(), composed, idle); err != nil || wrote == "" {
		t.Fatalf("a package that reads GGUF took nothing: %q %v", wrote, err)
	}
	after, _ := programRegistrationNow(k.run.d, key)
	i := slices.IndexFunc(after.Spec.Providers[0].Recipes, func(r registration.ModelRecipe) bool { return r.Model == "qwen2.5-0.5b" })
	if i < 0 || after.Spec.Providers[0].Recipes[i].Objects[0] != (registration.RecipeObject{Role: "weights", Store: "huggingface", Object: "sha256:aa"}) {
		t.Fatalf("recipes: %+v", after.Spec.Providers[0].Recipes)
	}

	// A package whose part reads safetensors takes a safetensors file a
	// person adds and refuses a GGUF.
	safetensors := strings.Replace(string(ours), `"formats": [
        "gguf"
      ],`, `"formats": [
        "safetensors"
      ],`, 1)
	if err := os.WriteFile(manifest, []byte(safetensors), 0o600); err != nil {
		t.Fatal(err)
	}
	records := []registration.Registration{after}
	for _, c := range []struct {
		object string
		takes  bool
	}{{"x.safetensors", true}, {"x.gguf", false}, {"sha256:cc", false}} {
		editor := &replaceRecorder{}
		var diagnostics bytes.Buffer
		err := hostInPackage(t.Context(), editor, records, packageHostRequest{command: "models host", name: "x", store: "store", object: c.object, format: source.FormatOf(c.object)}, io.Discard, &diagnostics)
		if c.takes && (err != nil || len(editor.specs) != 1 || editor.specs[0].Providers[0].Recipes[len(editor.specs[0].Providers[0].Recipes)-1].Objects[0].Object != c.object) {
			t.Fatalf("%s: a package that reads it did not take it: %v %s %+v", c.object, err, diagnostics.String(), editor.specs)
		}
		refusal := "No installed engine package takes models you add."
		if source.FormatOf(c.object) == "" {
			refusal = "The format of store/" + c.object + " isn't recognised."
		}
		if !c.takes && (err == nil || len(editor.specs) != 0 || !strings.Contains(diagnostics.String(), refusal)) {
			t.Fatalf("%s: a package that does not read it took it: %v %s", c.object, err, diagnostics.String())
		}
	}
}

// replaceRecorder applies every Replace and keeps its spec.
type replaceRecorder struct {
	providerRegistrationEditor
	specs []registration.RegistrationSpec
}

func (r *replaceRecorder) Replace(_ context.Context, _ string, spec registration.RegistrationSpec) (registration.Change, error) {
	r.specs = append(r.specs, spec)
	return registration.Change{Outcome: registration.OutcomeApplied}, nil
}

// The runtime ends after a Remove wrote its removal record and before the
// registry took the edit. The model stays listed; the person's next Remove
// takes it away, and a later Host of the model clears the record.
func TestARemoveCutBeforeTheRegistryEditLeavesATakenOverModelRemovable(t *testing.T) {
	k, key, composed := takenOverPackage(t)
	p := k.registry.providers
	idle := func(string, string) bool { return false }
	before, _ := programRegistrationNow(k.run.d, key)
	hosted := registrationHosted(before.Spec)
	kept := slices.DeleteFunc(slices.Clone(hosted), func(m hostedModel) bool { return m.Store == "store" && m.Object == "object" })
	p.recordHostingEdit(t.Context(), hosted, kept, nil, nil)
	if removed, _, err := p.modelHostRemovals(); err != nil || len(removed) != 1 {
		t.Fatalf("the first write left %v %v", removed, err)
	}
	for range 2 {
		if _, err := p.reconcileModelHost(t.Context(), composed, idle); err != nil {
			t.Fatal(err)
		}
		row, _ := programRegistrationNow(k.run.d, key)
		if !slices.Contains(names(registrationHosted(row.Spec)), "m=store/object") {
			t.Fatalf("the model left the list without the person's edit: %v", names(registrationHosted(row.Spec)))
		}
	}
	records, err := readAllRegistrations(t.Context(), k.native)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if found, err := unhostFromPackage(t.Context(), k.native, records, "models unhost", "store", "object", &out); !found || err != nil {
		t.Fatalf("unhost: %v %v %s", found, err, out.String())
	}
	if _, err := p.reconcileModelHost(t.Context(), composed, idle); err != nil {
		t.Fatal(err)
	}
	row, _ := programRegistrationNow(k.run.d, key)
	if slices.Contains(names(registrationHosted(row.Spec)), "m=store/object") {
		t.Fatal("the person's next Remove did not take the model away")
	}
	spec, err := cloneRegistrationSpec(row.Spec)
	if err != nil {
		t.Fatal(err)
	}
	for i, facet := range spec.Providers {
		if servesModality(facet, packageHostModality) {
			next := cloneProviderFacet(facet)
			hostModelInFacet(&next, next.Engines[0].ID, "m", registration.RecipeObject{Role: "model", Store: "store", Object: "object"})
			spec.Providers[i] = next
		}
	}
	if change, err := k.native.Replace(t.Context(), row.Revision, *spec); err != nil || change.Outcome != registration.OutcomeApplied {
		t.Fatalf("the person's Host: %+v %v", change, err)
	}
	if removed, _, err := p.modelHostRemovals(); err != nil || len(removed) != 0 {
		t.Fatalf("the person's Host kept the record: %v %v", removed, err)
	}
}

// The engine template's own package lists safetensors: after the takeover it
// gets a safetensors chat model whose folder on the disk states its
// architecture, keeps every model it hosted, takes no GGUF, and asks nothing.
func TestTheTemplatePackageTakesASafetensorsChatModelFromTheDisk(t *testing.T) {
	k, program := takeoverFixture(t)
	p := k.registry.providers
	if !p.takePackageNamesOver(t.Context()) {
		t.Fatal("the package did not take the model host over")
	}
	key := identity.NormalizeSubjectProgram(program)
	template, err := os.ReadFile(filepath.Join("..", "adopters", "engine-template", "manifest", enginePackageManifest))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(program), enginePackageManifest), template, 0o600); err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(t.TempDir(), "Qwen2.5-0.5B-Instruct")
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	header := []byte(`{"__metadata__":{"format":"pt"}}`)
	weights := append(binary.LittleEndian.AppendUint64(nil, uint64(len(header))), header...)
	if err := os.WriteFile(filepath.Join(folder, "model.safetensors"), weights, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "config.json"), []byte(`{"architectures":["Qwen2ForCausalLM"],"model_type":"qwen2"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	rel := "Qwen2.5-0.5B-Instruct/model.safetensors"
	descriptor := (source.Env{Headers: source.NewHeaders()}).Descriptor(filepath.Join(folder, "model.safetensors"), rel, "models")
	if descriptor["format"] != "safetensors" || descriptor["architecture"] != "qwen2" || descriptor["family"] == "" {
		t.Fatalf("the file's descriptor: %v", descriptor)
	}
	before, _ := programRegistrationNow(k.run.d, key)
	composed := storageservice.ComposedInventory{Stores: readStores("huggingface", "store", "models"), Manifests: []content.ManifestHolders{
		heldGGUF("store", "object", "sha256:11", map[string]string{"family": "m"}),
		heldGGUF("huggingface", "sha256:aa", "sha256:aa", map[string]string{"family": "smollm2-135m"}),
		{Manifest: content.Manifest{ID: "st-1", Kind: modelDescriptor, Store: "models", Descriptor: descriptor,
			Entries: []content.Entry{{Role: "weights", Locator: rel, Size: int64(len(weights))}}}},
	}}
	wrote, logged := reconcileLog(t, k, composed)
	if wrote == "" {
		t.Fatalf("the template package took nothing; log: %s", logged)
	}
	after, _ := programRegistrationNow(k.run.d, key)
	hosted := names(packageFacetHosted(after.Spec.Providers[0]))
	for _, kept := range names(packageFacetHosted(before.Spec.Providers[0])) {
		if !slices.Contains(hosted, kept) {
			t.Fatalf("the hosted model %s went: %v", kept, hosted)
		}
	}
	if !slices.Contains(hosted, descriptor["family"]+"=models/st-1") || slices.ContainsFunc(hosted, func(h string) bool { return strings.HasPrefix(h, "smollm2-135m=") }) {
		t.Fatalf("the template package hosts %v", hosted)
	}
	i := slices.IndexFunc(after.Spec.Providers[0].Recipes, func(r registration.ModelRecipe) bool { return r.Model == descriptor["family"] })
	if i < 0 || after.Spec.Providers[0].Recipes[i].Objects[0] != (registration.RecipeObject{Role: "weights", Store: "models", Object: "st-1"}) {
		t.Fatalf("recipes: %+v", after.Spec.Providers[0].Recipes)
	}
	if !k.run.d.lock(t.Context()) {
		t.Fatal("directory lock")
	}
	approval := k.run.d.v3.programApprovals[key]
	k.run.d.unlock()
	if approval.Pending {
		t.Fatalf("automatic hosting asked a question: %+v", approval)
	}
}
