package setup

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	cas "github.com/openabstractions/abstraction-cas/go"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	localsource "github.com/openabstractions/abstraction-storage-over-local-stores/go/source"
)

// The embedded nil editor fails if startup reaches any registry write.
type presenterPictureRegistry struct {
	engineRegistry
	page  fwire.DeclarationListV2
	reads int
}

func (r *presenterPictureRegistry) Declarations(context.Context) (fwire.DeclarationListV2, error) {
	r.reads++
	return wirePage(r.page)
}

func presenterPictureRow(d fwire.DeclarationWithExtensions, declarer string) fwire.DeclarationStateV2 {
	return fwire.DeclarationStateV2{State: fwire.DeclarationState{
		Declaration: d.Declaration, DeclaredBy: declarer, Readiness: fwire.DeclarationReadinessIdle,
	}, SupportedExtensions: d.SupportedExtensions}
}

func TestPresenterPictureStoreRefreshAndReadbackNeverEditRegistry(t *testing.T) {
	ctx := context.Background()
	for _, scenario := range []string{"wanted", "old record", "unresolved record", "absent", "unconfirmed absent", "confirmed absent",
		"off", "pending", "held", "retiring", "product", "different config path", "different program", "different argument", "failed config write", "failed config preparation", "missing sibling"} {
		t.Run(scenario, func(t *testing.T) {
			j, state, a, _, _ := pyTorchFixture(t)
			home, err := CurrentHome()
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Dir(pictureStoreConfig(home)), 0o700); err != nil {
				t.Fatal(err)
			}
			if scenario == "failed config write" {
				if err := os.Mkdir(pictureStoreConfig(home), 0o700); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(pictureStoreConfig(home), []byte("{}"), 0o600); err != nil {
				t.Fatal(err)
			}
			root := pictureStoreRoot(home)
			if scenario == "failed config preparation" {
				if err := os.MkdirAll(filepath.Dir(root), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(root, []byte("not a directory"), 0o600); err != nil {
					t.Fatal(err)
				}
			} else if err := os.MkdirAll(root, 0o700); err != nil {
				t.Fatal(err)
			}
			program := filepath.Join(t.TempDir(), "inventoryd.exe")
			if scenario != "missing sibling" {
				if err := os.WriteFile(program, []byte("inert image"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			declarer := filepath.Join(filepath.Dir(program), "Abstraction Panel.exe")
			wanted := pictureStoreDeclaration(program, pictureStoreConfig(home))
			old := pictureStoreDeclaration(program, filepath.Join(home.Config, "legacy", "inventoryd.json"))
			torch, err := expectedPyTorchDeclaration(a, []string{kleinCompact})
			if err != nil {
				t.Fatal(err)
			}
			state.EngineDeclarations = map[AppID]fwire.DeclarationWithExtensions{PyTorch: torch}
			effect := state.Effects["pytorch-engine"]
			effect.Phase = Installed
			state.Effects["pytorch-engine"] = effect
			store := presenterPictureRow(wanted, declarer)
			exact := scenario == "wanted" || scenario == "old record" || scenario == "unresolved record"
			if exact {
				store.State.Readiness = fwire.DeclarationReadinessReady
				store.State.Accepted = []string{"store:oa-picture"}
			}
			var wantErr error
			switch scenario {
			case "failed config write", "failed config preparation":
				wantErr = errPictureStoreConfigWrite
			case "old record":
				state.PictureStore = &pictureStoreRecord{Declaration: old, Confirmed: true}
			case "unresolved record":
				state.PictureStore = &pictureStoreRecord{Declaration: wanted, DeclareUnresolved: true}
			case "absent", "unconfirmed absent", "confirmed absent":
				if scenario != "absent" {
					state.PictureStore = &pictureStoreRecord{Declaration: old, Confirmed: scenario == "confirmed absent"}
				}
				store = fwire.DeclarationStateV2{}
				wantErr = errPictureStoreRegistrationMissing
			case "off":
				store.State.Readiness, store.State.Why = fwire.DeclarationReadinessDisabled, "operator"
			case "pending":
				store.State.Readiness, store.State.Why = fwire.DeclarationReadinessDisabled, "approval:pending"
			case "held", "retiring":
				store.State.Readiness, store.State.Why = fwire.DeclarationReadinessNotReady, scenario
			case "product":
				store.State.DeclaredBy = "product"
			case "different config path":
				state.PictureStore = &pictureStoreRecord{Declaration: old, Confirmed: true}
				store = presenterPictureRow(old, declarer)
				wantErr = errPictureStoreRegistrationChanged
			case "different program", "different argument":
				if scenario == "different program" {
					old.Declaration.Program = filepath.Join(home.Config, "inventoryd.exe")
				} else {
					old.Declaration.Arguments[5] = "--another-mode"
				}
				state.PictureStore = &pictureStoreRecord{Declaration: old, Confirmed: true}
				store = presenterPictureRow(old, declarer)
				wantErr = errPictureStoreRegistrationChanged
			}
			writePyTorchState(t, j, state)
			beforeJournal, err := os.ReadFile(j.Path)
			if err != nil {
				t.Fatal(err)
			}
			if scenario == "different config path" {
				foreign := old.Declaration.Arguments[4]
				if err := os.MkdirAll(filepath.Dir(foreign), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(foreign, []byte("unchanged"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			registry := &presenterPictureRegistry{page: fwire.DeclarationListV2{Outcome: fwire.DeclarationListOutcomePage,
				Revision: "anchored", Declarations: []fwire.DeclarationStateV2{presenterPictureRow(torch, declarer)}}}
			if store.State.Declaration.Name != "" {
				registry.page.Declarations = append(registry.page.Declarations, store)
			}
			var beforeRegistry fwire.DeclarationListV2
			if scenario == "different config path" {
				beforeRegistry, err = wirePage(registry.page)
				if err != nil {
					t.Fatal(err)
				}
			}
			oldRegistry, oldRead := setupEngineRegistry, pictureStoreRead
			setupEngineRegistry = func(context.Context) (engineRegistry, error) { return registry, nil }
			pictureStoreRead = func(ctx context.Context) (bool, error) {
				if !exact {
					t.Fatal("Presenter read inventory without an exact accepted row")
				}
				before, err := j.Load(ctx)
				if err != nil || !reflect.DeepEqual(wirePictureStore(before.PictureStore), wirePictureStore(state.PictureStore)) {
					t.Fatalf("Presenter confirmed the record before the inventory read: %+v, %v", before.PictureStore, err)
				}
				return true, nil
			}
			t.Cleanup(func() { setupEngineRegistry, pictureStoreRead = oldRegistry, oldRead })
			marker := pyTorchOperationLock(j)
			if scenario == "old record" {
				if err := os.WriteFile(marker, []byte("previous completion"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			err = reconcilePresenterPictureEngineAt(ctx, j, home, program)
			if data, readErr := os.ReadFile(marker); scenario == "old record" {
				if readErr != nil || string(data) != "previous completion" {
					t.Fatalf("Presenter changed the existing operation marker: %q %v", data, readErr)
				}
			} else if !errors.Is(readErr, os.ErrNotExist) {
				t.Fatalf("Presenter published an operation marker: %q %v", data, readErr)
			}
			if exact && err != nil || !exact && err == nil || wantErr != nil && !errors.Is(err, wantErr) {
				t.Fatalf("%s returned %v", scenario, err)
			}
			if wantErr == errPictureStoreConfigWrite && strings.Contains(err.Error(), home.Config) {
				t.Fatalf("configuration failure included its private location: %v", err)
			}
			if raw, err := os.ReadFile(j.Path); err != nil || !bytes.Equal(raw, beforeJournal) {
				t.Fatalf("Presenter changed the Setup journal: %v", err)
			}
			after, err := j.Load(ctx)
			wantReads := 1
			if exact {
				wantReads = 3
			}
			if err != nil || registry.reads != wantReads || !sameEngineDeclaration(after.EngineDeclarations[PyTorch], torch) {
				t.Fatalf("readback changed PyTorch or missed its read count: %d, want %d, %v", registry.reads, wantReads, err)
			}
			if !reflect.DeepEqual(wirePictureStore(after.PictureStore), wirePictureStore(state.PictureStore)) {
				t.Fatalf("unexpected private registration record: %+v, want %+v", after.PictureStore, state.PictureStore)
			}
			if scenario == "failed config preparation" {
				if raw, err := os.ReadFile(pictureStoreConfig(home)); err != nil || string(raw) != "{}" {
					t.Fatalf("invalid preparation changed the earlier file: %q %v", raw, err)
				}
				if err := registerPictureStoreAt(ctx, j, home, program, nil); !errors.Is(err, errPictureStoreConfigWrite) || registry.reads != 2 {
					t.Fatalf("Configure did not diagnose after refused preparation: %v, reads %d", err, registry.reads)
				}
			} else if scenario == "failed config write" {
				info, err := os.Lstat(pictureStoreConfig(home))
				if err != nil || !info.IsDir() {
					t.Fatalf("a refused write changed the existing name: %v, %v", info, err)
				}
				if err := registerPictureStoreAt(ctx, j, home, program, nil); !errors.Is(err, errPictureStoreConfigWrite) || registry.reads != 2 {
					t.Fatalf("Configure did not diagnose after the refused write: %v, reads %d", err, registry.reads)
				}
			} else if loaded, err := localsource.LoadConfig(pictureStoreConfig(home)); err != nil || len(loaded.ExtraRoots) != 1 {
				t.Fatalf("startup did not refresh its private catalogue: %+v, %v", loaded, err)
			}
			if scenario == "different config path" {
				foreign := old.Declaration.Arguments[4]
				if err := registerPictureStoreAt(ctx, j, home, program, nil); !errors.Is(err, wantErr) || registry.reads != 2 {
					t.Fatalf("Configure changed or failed to diagnose the listed store: %v, reads %d", err, registry.reads)
				}
				if raw, err := os.ReadFile(foreign); err != nil || string(raw) != "unchanged" {
					t.Fatalf("Configure changed the registered configuration: %q, %v", raw, err)
				}
				afterJournal, err := os.ReadFile(j.Path)
				if err != nil || !bytes.Equal(afterJournal, beforeJournal) {
					t.Fatalf("Presenter or Configure changed the private registration record: %v", err)
				}
				afterRegistry, err := wirePage(registry.page)
				if err != nil || !reflect.DeepEqual(afterRegistry, beforeRegistry) {
					t.Fatalf("Presenter or Configure changed the registry: %v", err)
				}
			}
		})
	}
}

func TestPresenterCatalogueUsesTheExistingProviderOperationLock(t *testing.T) {
	j, state, _, _, _ := pyTorchFixture(t)
	home, err := CurrentHome()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(pictureStoreRoot(home), 0o700); err != nil {
		t.Fatal(err)
	}
	effect := state.Effects["pytorch-engine"]
	effect.Phase = Installed
	state.Effects["pytorch-engine"] = effect
	writePyTorchState(t, j, state)

	unlock, err := cas.LockContext(t.Context(), pyTorchOperationLock(j), false)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	oldRegistry := setupEngineRegistry
	setupEngineRegistry = func(context.Context) (engineRegistry, error) {
		t.Fatal("Presenter read the registry without the provider operation lock")
		return nil, nil
	}
	t.Cleanup(func() { setupEngineRegistry = oldRegistry })
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	err = reconcilePresenterPictureEngineAt(ctx, j, home, filepath.Join(t.TempDir(), "inventoryd.exe"))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("contended operation lock: %v", err)
	}
	if _, err := os.Lstat(pictureStoreConfig(home)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Presenter wrote a catalogue without the provider operation lock: %v", err)
	}
}

func wirePictureStore(record *pictureStoreRecord) *pictureStoreRecord {
	if record == nil {
		return nil
	}
	return &pictureStoreRecord{Declaration: wireEmptyLists(record.Declaration), Confirmed: record.Confirmed,
		DeclareUnresolved: record.DeclareUnresolved}
}
