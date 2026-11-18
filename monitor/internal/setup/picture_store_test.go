package setup

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	torch "github.com/openabstractions/abstraction-provider-pytorch/go/torch"
	localsource "github.com/openabstractions/abstraction-storage-over-local-stores/go/source"
)

// The picture store's catalogue names every file of every PyTorch image set
// Setup offers, at the path it stages it at, by the provider's own digest,
// so the router's installed check finds each role digest it asks for, and
// names each set as a model made of exactly those files.
func TestPictureStorePinsEveryFileOfEveryOfferedImageSet(t *testing.T) {
	files, models := pictureStoreCatalogue()
	pins := map[string]localsource.PinnedFile{}
	for _, pin := range files {
		pins[pin.Path] = pin
	}
	sets := map[string][]string{}
	for _, m := range models {
		sets[m.Name] = m.Files
	}
	offered := 0
	for _, offer := range PictureModelOffers(PyTorch) {
		set, ok := torch.TorchModelSetNamed(offer.Plan.Model)
		if !ok || set.Profile != "image" {
			t.Fatalf("offer %s names no PyTorch image set", offer.Plan.Model)
		}
		offered++
		var want []string
		for _, f := range set.Files {
			p := torch.Flux2Klein4BTorch.Name + "/" + f.Locators[len(f.Locators)-1]
			if pin, ok := pins[p]; !ok || pin.SHA256 != f.SHA256 || pin.Size != f.Size || pin.Role != f.Role {
				t.Fatalf("%s's %s is pinned as %+v", set.Name, f.Role, pins[p])
			}
			want = append(want, p)
		}
		if !slices.Equal(sets[set.Name], want) {
			t.Fatalf("model %s is made of %v", set.Name, sets[set.Name])
		}
	}
	if offered != 3 {
		t.Fatalf("%d PyTorch image sets offered", offered)
	}
}

// Setup registers OA's picture store once: the inventoryd configuration
// names the folder alone with the catalogue, and the declaration reads only
// that configuration for store oa-picture. A missing or changed recorded
// store stays untouched.
func TestPictureStoreRegistersOnceAndPreservesExistingRegistration(t *testing.T) {
	ctx := context.Background()
	j, _, _, _, _ := pyTorchFixture(t)
	home, err := CurrentHome()
	if err != nil {
		t.Fatal(err)
	}
	events := []string{}
	registry := &theNoiseRegistryFake{readiness: fwire.DeclarationReadinessReady, accepted: []string{"store:oa-picture"}, withdrawOutcome: fwire.DeclarationEditOutcomeApplied,
		declareOutcome: fwire.DeclarationEditOutcomeApplied, events: &events}
	old, oldRead := setupEngineRegistry, pictureStoreRead
	setupEngineRegistry = func(context.Context) (engineRegistry, error) { return registry, nil }
	pictureStoreRead = func(context.Context) (bool, error) { return true, nil }
	t.Cleanup(func() { setupEngineRegistry, pictureStoreRead = old, oldRead })
	program := filepath.Join(t.TempDir(), "inventoryd.exe")
	registry.declaredBy = filepath.Join(filepath.Dir(program), "Abstraction Panel.exe")

	// No staged picture model: no store.
	if err := registerPictureStoreAt(ctx, j, home, program, nil); !errors.Is(err, errPictureStoreInventory) || registry.declares != 0 {
		t.Fatalf("registered without a picture folder: %v %d", err, registry.declares)
	}
	if err := os.MkdirAll(pyTorchModelStage(home), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := registerPictureStoreAt(ctx, j, home, program, nil); err != nil || registry.declares != 1 {
		t.Fatalf("register: %v %d", err, registry.declares)
	}
	got := registry.declaration.Declaration
	config := pictureStoreConfig(home)
	if got.Name != "oa-setup-picture" || got.Program != program || !slices.Equal(got.Resources, []string{"store:oa-picture"}) ||
		!slices.Equal(got.Contracts, []string{"abstraction.storage/inventory-source@1"}) ||
		!slices.Equal(got.Arguments, []string{"serve", "--endpoint", "{endpoint}", "--config", config, "--config-roots-only"}) {
		t.Fatalf("declared %+v", got)
	}
	loaded, err := localsource.LoadConfig(config)
	if err != nil {
		t.Fatal(err)
	}
	files, models := pictureStoreCatalogue()
	if len(loaded.ExtraRoots) != 1 || loaded.ExtraRoots[0].Store != "oa-picture" || loaded.ExtraRoots[0].ExpectedFileKey == "" ||
		!slices.Equal(loaded.ExtraRoots[0].Files, files) || len(loaded.ExtraRoots[0].Models) != len(models) {
		t.Fatalf("config %+v", loaded)
	}
	if state, err := j.Load(ctx); err != nil || state.PictureStore == nil || !state.PictureStore.Confirmed {
		t.Fatalf("journal %+v %v", state.PictureStore, err)
	}
	// Current: nothing changes.
	if err := registerPictureStoreAt(ctx, j, home, program, nil); err != nil || registry.declares != 1 || len(events) != 0 {
		t.Fatalf("a current store was declared again: %v %d %v", err, registry.declares, events)
	}
	// A changed program cannot be substituted by an ordinary repair.
	moved := filepath.Join(t.TempDir(), "inventoryd.exe")
	if err := registerPictureStoreAt(ctx, j, home, moved, nil); !errors.Is(err, errPictureStoreRegistrationChanged) ||
		registry.declares != 1 || len(events) != 0 || registry.declaration.Declaration.Program != program {
		t.Fatalf("replace: %v %d %v", err, registry.declares, events)
	}
	// An absent confirmed store stays absent.
	registry.declaration = nil
	if err := registerPictureStoreAt(ctx, j, home, moved, nil); !errors.Is(err, errPictureStoreRegistrationMissing) ||
		registry.declares != 1 || registry.declaration != nil {
		t.Fatalf("a removed store was declared again: %v %d", err, registry.declares)
	}
	// The person approves Setup's plan again: the removal is kept.
	state, err := j.Load(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := j.SavePlan(ctx, state.Plan); err != nil {
		t.Fatal(err)
	}
	if err := registerPictureStoreAt(ctx, j, home, moved, nil); !errors.Is(err, errPictureStoreRegistrationMissing) ||
		registry.declares != 1 || registry.declaration != nil {
		t.Fatalf("a removed store was declared again after a plan save: %v %d", err, registry.declares)
	}
}

type pictureStoreDeclareFixture struct {
	theNoiseRegistryFake
	listCalls       int
	keepsNothing    bool
	readbackRefused bool
}

func (r *pictureStoreDeclareFixture) Declarations(ctx context.Context) (fwire.DeclarationListV2, error) {
	r.listCalls++
	if r.readbackRefused && r.listCalls == 2 {
		return fwire.DeclarationListV2{Outcome: fwire.DeclarationListOutcomeForbidden}, nil
	}
	return r.theNoiseRegistryFake.Declarations(ctx)
}

func (r *pictureStoreDeclareFixture) Declare(ctx context.Context, revision string, d fwire.DeclarationWithExtensions) (fwire.DeclarationChange, error) {
	change, err := r.theNoiseRegistryFake.Declare(ctx, revision, d)
	if r.keepsNothing {
		r.declaration = nil
	}
	return change, err
}

func TestPictureStoreConfirmsOnlyAnExactRegistryReadback(t *testing.T) {
	for _, test := range []struct {
		name              string
		keepsNothing      bool
		legacyUnconfirmed bool
		declareError      error
		declined          bool
		wantError         error
	}{
		{name: "applied with no row", keepsNothing: true, wantError: errPictureStoreRegistrationMissing},
		{name: "lost reply with exact row", declareError: errors.New("reply lost")},
		{name: "older unconfirmed record", legacyUnconfirmed: true},
		{name: "definite conflict", keepsNothing: true, declined: true, wantError: errPictureStoreRegistrationMissing},
	} {
		t.Run(test.name, func(t *testing.T) {
			j, _, _, _, _ := pyTorchFixture(t)
			home, err := CurrentHome()
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(pictureStoreRoot(home), 0o700); err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			registry := &pictureStoreDeclareFixture{
				theNoiseRegistryFake: theNoiseRegistryFake{
					declaredBy:     filepath.Join(dir, "Abstraction Panel.exe"),
					readiness:      fwire.DeclarationReadinessReady,
					accepted:       []string{"store:oa-picture"},
					declareOutcome: fwire.DeclarationEditOutcomeApplied,
					declareError:   test.declareError,
				},
				keepsNothing: test.keepsNothing,
			}
			oldRegistry, oldRead := setupEngineRegistry, pictureStoreRead
			setupEngineRegistry = func(context.Context) (engineRegistry, error) { return registry, nil }
			pictureStoreRead = func(context.Context) (bool, error) { return true, nil }
			t.Cleanup(func() { setupEngineRegistry, pictureStoreRead = oldRegistry, oldRead })
			program := filepath.Join(dir, "inventoryd.exe")
			if test.legacyUnconfirmed {
				record := &pictureStoreRecord{Declaration: pictureStoreDeclaration(program, pictureStoreConfig(home))}
				if err := j.changePictureStore(t.Context(), nil, record); err != nil {
					t.Fatal(err)
				}
			}
			if test.declined {
				registry.declareOutcome = fwire.DeclarationEditOutcomeConflict
			}
			if err := registerPictureStoreAt(t.Context(), j, home, program, nil); !errors.Is(err, test.wantError) {
				t.Fatalf("Configure returned %v, want %v", err, test.wantError)
			}
			state, err := j.Load(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			wantReads := 2
			if test.wantError == nil {
				wantReads += 2
			}
			if registry.declares != 1 || registry.listCalls != wantReads || state.PictureStore == nil ||
				state.PictureStore.Confirmed != (test.wantError == nil) ||
				state.PictureStore.DeclareUnresolved != (test.keepsNothing && !test.declined) {
				t.Fatalf("declare=%d reads=%d record=%+v", registry.declares, registry.listCalls, state.PictureStore)
			}
			if test.declined {
				registry.declareOutcome, registry.keepsNothing = fwire.DeclarationEditOutcomeApplied, false
				if err := registerPictureStoreAt(t.Context(), j, home, program, nil); err != nil || registry.declares != 2 {
					t.Fatalf("a new press after a definite conflict could not register: %v, %d sends", err, registry.declares)
				}
			}
		})
	}
}

func TestPictureStoreUncertainDeclareWaitsForExactReadback(t *testing.T) {
	for _, test := range []struct {
		name           string
		readbackDenied bool
	}{
		{name: "lost reply with no row"},
		{name: "lost reply with refused readback", readbackDenied: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := t.Context()
			j, _, _, _, _ := pyTorchFixture(t)
			home, err := CurrentHome()
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(pictureStoreRoot(home), 0o700); err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			program := filepath.Join(dir, "inventoryd.exe")
			wanted := pictureStoreDeclaration(program, pictureStoreConfig(home))
			lost := errors.New("reply lost")
			registry := &pictureStoreDeclareFixture{
				theNoiseRegistryFake: theNoiseRegistryFake{
					declaredBy:     filepath.Join(dir, "Abstraction Panel.exe"),
					readiness:      fwire.DeclarationReadinessReady,
					accepted:       []string{"store:oa-picture"},
					declareOutcome: fwire.DeclarationEditOutcomeApplied,
					declareError:   lost,
				},
				keepsNothing: true, readbackRefused: test.readbackDenied,
			}
			oldRegistry, oldRead := setupEngineRegistry, pictureStoreRead
			t.Cleanup(func() { setupEngineRegistry, pictureStoreRead = oldRegistry, oldRead })
			setupEngineRegistry = func(context.Context) (engineRegistry, error) { return registry, nil }
			var inventoryReads int
			pictureStoreRead = func(context.Context) (bool, error) {
				inventoryReads++
				return true, nil
			}
			if err := registerPictureStoreAt(ctx, j, home, program, nil); !errors.Is(err, lost) || registry.declares != 1 || inventoryReads != 0 {
				t.Fatalf("first unreadable Declare: %v, %d sends, %d inventory reads", err, registry.declares, inventoryReads)
			}
			saved, err := j.Load(ctx)
			if err != nil || saved.PictureStore == nil || saved.PictureStore.Confirmed || !saved.PictureStore.DeclareUnresolved ||
				!samePictureStoreDeclaration(saved.PictureStore.Declaration, wanted) {
				t.Fatalf("first attempt did not retain the unconfirmed intent: %+v, %v", saved.PictureStore, err)
			}
			beforeRetry, err := os.ReadFile(j.Path)
			if err != nil {
				t.Fatal(err)
			}
			// A new Configure starts from the persisted intent while Registry
			// still has no row. Only a later exact observation can settle it.
			if err := registerPictureStoreAt(ctx, Journal{Path: j.Path}, home, program, nil); err == nil || registry.declares != 1 || inventoryReads != 0 {
				t.Fatalf("retry while Declare remains unresolved: %v, %d sends, %d inventory reads", err, registry.declares, inventoryReads)
			}
			afterRetry, err := os.ReadFile(j.Path)
			if err != nil || !bytes.Equal(beforeRetry, afterRetry) {
				t.Fatalf("unresolved retry changed the durable intent: %v", err)
			}
			registry.declaration = &wanted
			if err := registerPictureStoreAt(ctx, Journal{Path: j.Path}, home, program, nil); err != nil || registry.declares != 1 || inventoryReads != 1 {
				t.Fatalf("exact late readback did not settle the original attempt: %v, %d sends, %d inventory reads", err, registry.declares, inventoryReads)
			}
			saved, err = j.Load(ctx)
			if err != nil || saved.PictureStore == nil || !saved.PictureStore.Confirmed || saved.PictureStore.DeclareUnresolved ||
				!samePictureStoreDeclaration(saved.PictureStore.Declaration, wanted) {
				t.Fatalf("recovery did not confirm the exact readback: %+v, %v", saved.PictureStore, err)
			}
		})
	}
}

// Without a Setup-installed PyTorch engine the reconcile does nothing.
func TestReconcilePictureEngineWithoutPyTorchDoesNothing(t *testing.T) {
	j, state, _, _, _ := pyTorchFixture(t)
	old := setupEngineRegistry
	setupEngineRegistry = func(context.Context) (engineRegistry, error) {
		t.Fatal("the registry was read")
		return nil, nil
	}
	t.Cleanup(func() { setupEngineRegistry = old })
	if err := ReconcilePictureEngine(context.Background(), j); err != nil {
		t.Fatal(err)
	}
	effect := state.Effects["pytorch-engine"]
	effect.Removing = true
	state.Effects["pytorch-engine"] = effect
	writePyTorchState(t, j, state)
	if err := ReconcilePictureEngine(context.Background(), j); err == nil || err.Error() != "PyTorch removal is in progress" {
		t.Fatalf("startup did not report the removal without touching the registry: %v", err)
	}
}
