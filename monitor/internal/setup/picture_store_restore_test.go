package setup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
)

type pictureStoreUnreadRegistry struct{ engineRegistryFake }

func (r *pictureStoreUnreadRegistry) Declarations(context.Context) (fwire.DeclarationListV2, error) {
	return fwire.DeclarationListV2{}, errors.New("registry unreadable")
}

// Setup's record confirms OA's picture store and its folder holds a set,
// and the registry has lost the row: a Presenter start declares the
// recorded declaration again and confirms it. A row the registry lists,
// turned off included, and a registry that cannot be read, leave it.
func TestPresenterStartDeclaresALostPictureStoreAgain(t *testing.T) {
	ctx := t.Context()
	j, _, _, _, _ := pyTorchFixture(t)
	home, err := CurrentHome()
	if err != nil {
		t.Fatal(err)
	}
	set := filepath.Join(pictureStoreRoot(home), "sd", "user.fixture-set")
	if err := os.MkdirAll(set, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(set, "weights.safetensors"), []byte("w"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	program := filepath.Join(dir, "inventoryd.exe")
	if err := os.WriteFile(program, []byte("program"), 0o600); err != nil {
		t.Fatal(err)
	}
	registry := &engineRegistryFake{readiness: fwire.DeclarationReadinessReady, accepted: []string{"store:oa-picture"},
		declareOutcome: fwire.DeclarationEditOutcomeApplied, declaredBy: filepath.Join(dir, "OpenAbstractions Presenter.exe")}
	var current engineRegistry = registry
	oldRegistry, oldRead, oldProgram := setupEngineRegistry, pictureStoreRead, presenterStoreProgram
	setupEngineRegistry = func(context.Context) (engineRegistry, error) { return current, nil }
	pictureStoreRead = func(context.Context) (bool, error) { return true, nil }
	presenterStoreProgram = func() (string, error) { return program, nil }
	t.Cleanup(func() {
		setupEngineRegistry, pictureStoreRead, presenterStoreProgram = oldRegistry, oldRead, oldProgram
	})

	if err := registerPictureStoreAt(ctx, j, home, program, nil); err != nil || registry.declares != 1 {
		t.Fatalf("Configure: %v %d", err, registry.declares)
	}
	recorded := *registry.declaration

	// A turned-off row stays as it is.
	registry.readiness = fwire.DeclarationReadinessDisabled
	_ = ReconcilePictureEngine(ctx, j)
	if registry.declares != 1 {
		t.Fatalf("a listed, turned-off store was declared again")
	}

	// An unreadable registry repairs nothing.
	registry.declaration = nil
	current = &pictureStoreUnreadRegistry{}
	_ = ReconcilePictureEngine(ctx, j)
	if registry.declares != 1 {
		t.Fatalf("an unreadable registry read as a missing store")
	}

	// The registry lost the row: the next start declares it again.
	current = registry
	registry.readiness = fwire.DeclarationReadinessReady
	_ = ReconcilePictureEngine(ctx, j)
	if registry.declares != 2 || registry.declaration == nil || !samePictureStoreDeclaration(*registry.declaration, recorded) {
		t.Fatalf("the lost store was not declared again: %d %+v", registry.declares, registry.declaration)
	}
	if state, err := j.Load(ctx); err != nil || state.PictureStore == nil || !state.PictureStore.Confirmed {
		t.Fatalf("record after the repair: %+v %v", state.PictureStore, err)
	}

	// Another program than the recorded one stays absent.
	registry.declaration = nil
	moved := filepath.Join(t.TempDir(), "inventoryd.exe")
	if err := os.WriteFile(moved, []byte("program"), 0o600); err != nil {
		t.Fatal(err)
	}
	presenterStoreProgram = func() (string, error) { return moved, nil }
	_ = ReconcilePictureEngine(ctx, j)
	if registry.declares != 2 || registry.declaration != nil {
		t.Fatalf("a store with another program was declared: %d", registry.declares)
	}
}

// A start that stopped after marking the record and before the store was
// confirmed, before or after its declaration attempt, goes on at the next
// start.
func TestAnInterruptedPictureStoreRestoreGoesOnAtTheNextStart(t *testing.T) {
	for _, sent := range []bool{false, true} {
		t.Run(map[bool]string{false: "before the declaration", true: "after the attempt"}[sent], func(t *testing.T) {
			ctx := t.Context()
			j, _, _, _, _ := pyTorchFixture(t)
			home, err := CurrentHome()
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Join(pictureStoreRoot(home), "sd", "user.fixture-set"), 0o700); err != nil {
				t.Fatal(err)
			}
			program := filepath.Join(t.TempDir(), "inventoryd.exe")
			if err := os.WriteFile(program, []byte("program"), 0o600); err != nil {
				t.Fatal(err)
			}
			registry := &engineRegistryFake{readiness: fwire.DeclarationReadinessReady, accepted: []string{"store:oa-picture"},
				declareOutcome: fwire.DeclarationEditOutcomeApplied, declaredBy: filepath.Join(filepath.Dir(program), "OpenAbstractions Presenter.exe")}
			oldRegistry, oldRead, oldProgram := setupEngineRegistry, pictureStoreRead, presenterStoreProgram
			setupEngineRegistry = func(context.Context) (engineRegistry, error) { return registry, nil }
			pictureStoreRead = func(context.Context) (bool, error) { return true, nil }
			presenterStoreProgram = func() (string, error) { return program, nil }
			t.Cleanup(func() {
				setupEngineRegistry, pictureStoreRead, presenterStoreProgram = oldRegistry, oldRead, oldProgram
			})

			// The registry lost the row; the start stopped mid-restore.
			declaration := wireEmptyLists(pictureStoreDeclaration(program, pictureStoreConfig(home)))
			if err := j.changePictureStore(ctx, nil, &pictureStoreRecord{Declaration: declaration, Confirmed: true}); err != nil {
				t.Fatal(err)
			}
			restoreStops = func() bool { return true }
			if !sent {
				_ = ReconcilePictureEngine(ctx, j)
			} else {
				restoreStops = func() bool { return false }
				registry.declareOutcome = fwire.DeclarationEditOutcomeApplied
				registry.declareError = errors.New("the start stopped")
				_ = ReconcilePictureEngine(ctx, j)
				registry.declaration, registry.declareError = nil, nil
			}
			restoreStops = func() bool { return false }
			before := registry.declares
			_ = ReconcilePictureEngine(ctx, j)
			state, err := j.Load(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if registry.declares != before+1 || registry.declaration == nil || state.PictureStore == nil || !state.PictureStore.Confirmed {
				t.Fatalf("the next start did not go on: declares %d -> %d, record %+v", before, registry.declares, state.PictureStore)
			}
		})
	}
}
