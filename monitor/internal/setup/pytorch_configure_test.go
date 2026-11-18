package setup

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
)

func TestPyTorchConfigureAndPresenterRefuseUnusableRegistration(t *testing.T) {
	for _, test := range []struct {
		name      string
		wantError string
	}{
		{"missing registration", "the PyTorch registration is missing"},
		{"turned off", "registration disabled (operator)"},
		{"wrong live declaration", errForeignDeclaration.Error()},
		{"exact successor with only the old saved declaration", errForeignDeclaration.Error()},
		{"unrecognized saved declaration", errPyTorchRegistrationUnrecognized.Error()},
		{"missing program", registryProgramMissing},
		{"missing picture store", errPictureStoreRegistrationMissing.Error()},
	} {
		t.Run(test.name, func(t *testing.T) {
			for _, configured := range []bool{false, true} {
				name := "not yet configured"
				if configured {
					name = "already configured"
				}
				t.Run(name, func(t *testing.T) {
					ctx := t.Context()
					f := newPairFixture(t)
					f.installed, f.read = []string{kleinCompact}, true
					home, err := CurrentHome()
					if err != nil {
						t.Fatal(err)
					}
					storeProgram := filepath.Join(t.TempDir(), "inventoryd.exe")
					usePictureStoreProgram(t, storeProgram)
					switch test.name {
					case "missing registration":
						f.registry.declaration = nil
					case "turned off":
						f.registry.readiness, f.registry.why = fwire.DeclarationReadinessDisabled, "operator"
					case "wrong live declaration":
						wrong := f.before
						wrong.Declaration.Arguments = slices.Clone(wrong.Declaration.Arguments)
						wrong.Declaration.Arguments[slices.Index(wrong.Declaration.Arguments, "--resource")+1] = "card:1"
						f.registry.declaration = &wrong
					case "exact successor with only the old saved declaration":
						f.installed = []string{kleinCompact, zImage}
						listed, err := expectedPyTorchDeclaration(f.a, f.installed)
						if err != nil {
							t.Fatal(err)
						}
						f.registry.declaration = &listed
					case "unrecognized saved declaration":
						setup, err := f.j.Load(ctx)
						if err != nil {
							t.Fatal(err)
						}
						saved := f.before
						saved.Declaration.Arguments = slices.Clone(saved.Declaration.Arguments)
						saved.Declaration.Arguments[slices.Index(saved.Declaration.Arguments, "--image-model")+1] = "unknown-image-set"
						setup.EngineDeclarations[PyTorch] = saved
						writePyTorchState(t, f.j, setup)
						f.registry.declaration = &saved
					case "missing program":
						f.registry.readiness, f.registry.why = fwire.DeclarationReadinessDisabled, registryProgramMissing
					case "missing picture store":
						setup, err := f.j.Load(ctx)
						if err != nil {
							t.Fatal(err)
						}
						setup.PictureStore = &pictureStoreRecord{
							Declaration: pictureStoreDeclaration(storeProgram, pictureStoreConfig(home)),
							Confirmed:   true,
						}
						writePyTorchState(t, f.j, setup)
						f.registry.pictureStore = nil
					}

					controller, err := DefaultPyTorchController(f.j)
					if err != nil {
						t.Fatal(err)
					}
					stage := writeApprovedPyTorchModel(t, controller, configured)
					setupBefore := readPyTorchFixtureFile(t, f.j.Path)
					modelBefore := readPyTorchFixtureFile(t, controller.JournalPath)
					registryBefore, err := f.registry.Declarations(ctx)
					if err != nil {
						t.Fatal(err)
					}
					if err := ReconcilePictureEngine(ctx, f.j); err == nil || !strings.Contains(err.Error(), test.wantError) {
						t.Fatalf("Presenter did not report %q: %v", test.wantError, err)
					}
					// Use a distinguishable catalogue after Presenter's independent refresh.
					config := pictureStoreConfig(home)
					configBefore := []byte("{}")
					if err := os.WriteFile(config, configBefore, 0o600); err != nil {
						t.Fatal(err)
					}
					status, configureErr := controller.Configure(ctx, false, nil)
					if configureErr == nil || !strings.Contains(configureErr.Error(), test.wantError) ||
						status.Ready || status.ProviderConfigured != configured || status.ProviderConfiguring {
						t.Fatalf("Configure reported %v, Ready %t, configured %t, configuring %t",
							configureErr, status.Ready, status.ProviderConfigured, status.ProviderConfiguring)
					}
					registryAfter, err := f.registry.Declarations(ctx)
					if err != nil || !reflect.DeepEqual(registryBefore, registryAfter) ||
						f.registry.declares != 0 || len(*f.events) != 0 || len(f.installs) != 0 || len(f.wakes) != 0 {
						t.Fatalf("registry or provider effects changed: %v, %v, %v, %v", err, *f.events, f.installs, f.wakes)
					}
					if !bytes.Equal(setupBefore, readPyTorchFixtureFile(t, f.j.Path)) ||
						!bytes.Equal(modelBefore, readPyTorchFixtureFile(t, controller.JournalPath)) {
						t.Fatal("Presenter or Configure changed the existing Setup journals")
					}
					if test.name != "missing picture store" && !bytes.Equal(configBefore, readPyTorchFixtureFile(t, config)) {
						t.Fatal("Configure refreshed the picture catalogue after refusing the engine")
					}
					for _, asset := range controller.Plan.Assets {
						if err := checkModelStage(ctx, stage.Effects[asset.ID].StagedPath, asset.Download); err != nil {
							t.Fatalf("Configure changed the verified file %s: %v", asset.ID, err)
						}
					}
				})
			}
		})
	}
}

func TestPyTorchConfigureCanFinishApprovedFirstRegistration(t *testing.T) {
	ctx := t.Context()
	f := newPairFixture(t)
	f.installed, f.read = []string{kleinCompact}, true
	setup, err := f.j.Load(ctx)
	if err != nil {
		t.Fatal(err)
	}
	setup.EngineDeclarations = nil
	writePyTorchState(t, f.j, setup)
	f.registry.declaration = nil

	controller, err := DefaultPyTorchController(f.j)
	if err != nil {
		t.Fatal(err)
	}
	writeApprovedPyTorchModel(t, controller, false)
	checks := countPyTorchEngineChecks(t)
	status, err := controller.Configure(ctx, false, nil)
	if err != nil || !status.Ready || !status.ProviderConfigured || f.registry.declares != 1 || *checks != 1 {
		t.Fatalf("first Configure: Ready %t, configured %t, declarations %d, engine checks %d, error %v",
			status.Ready, status.ProviderConfigured, f.registry.declares, *checks, err)
	}
}

// countPyTorchEngineChecks lets Configure's final readiness run the engine
// check and counts it. Other provider effects keep the fixture's refusal.
func countPyTorchEngineChecks(t *testing.T) *int {
	t.Helper()
	checks, cli := new(int), pyTorchCLI
	pyTorchCLI = func(ctx context.Context, args ...string) error {
		if len(args) >= 2 && args[0] == "engine" && args[1] == "check" {
			*checks++
			return nil
		}
		return cli(ctx, args...)
	}
	t.Cleanup(func() { pyTorchCLI = cli })
	return checks
}

func TestPyTorchConfigureChecksVerifiedFilesBeforeRegistry(t *testing.T) {
	ctx := t.Context()
	f := newPairFixture(t)
	controller, err := DefaultPyTorchController(f.j)
	if err != nil {
		t.Fatal(err)
	}
	stage := writeApprovedPyTorchModel(t, controller, false)
	asset := controller.Plan.Assets[0]
	file := stage.Effects[asset.ID].StagedPath
	data := readPyTorchFixtureFile(t, file)
	data[0] ^= 1
	if err := os.WriteFile(file, data, 0o600); err != nil {
		t.Fatal(err)
	}
	reads := 0
	setupEngineRegistry = func(context.Context) (engineRegistry, error) {
		reads++
		return f.registry, nil
	}
	status, err := controller.Configure(ctx, false, nil)
	if err == nil || !strings.Contains(err.Error(), "check PyTorch model file "+asset.Path) ||
		status.Ready || status.ProviderConfigured || status.ProviderConfiguring || reads != 0 {
		t.Fatalf("Configure of changed file: status %+v, error %v, Registry reads %d", status, err, reads)
	}
}

func TestPyTorchConfigureClearsInterruptedMarkerOnRegistrationRefusal(t *testing.T) {
	ctx := t.Context()
	f := newPairFixture(t)
	f.registry.declaration = nil
	controller, err := DefaultPyTorchController(f.j)
	if err != nil {
		t.Fatal(err)
	}
	stage := writeApprovedPyTorchModel(t, controller, false)
	if err := controller.setConfiguring(ctx, true); err != nil {
		t.Fatal(err)
	}
	setupBefore := readPyTorchFixtureFile(t, f.j.Path)
	status, err := controller.Configure(ctx, false, nil)
	if err == nil || !strings.Contains(err.Error(), errPyTorchRegistrationMissing.Error()) ||
		status.Ready || status.ProviderConfigured || status.ProviderConfiguring {
		t.Fatalf("interrupted Configure: status %+v, error %v", status, err)
	}
	if !bytes.Equal(setupBefore, readPyTorchFixtureFile(t, f.j.Path)) ||
		f.registry.declares != 0 || len(*f.events) != 0 || len(f.installs) != 0 || len(f.wakes) != 0 {
		t.Fatal("interrupted Configure changed Setup's engine record, Registry, or provider")
	}
	state, err := controller.load(ctx)
	if err != nil || !reflect.DeepEqual(state.Effects, stage.Effects) {
		t.Fatalf("interrupted Configure changed verified files: %+v, %v", state.Effects, err)
	}
}

func TestPyTorchConfigureUsesCheckedRegistryRevisionForPictureStore(t *testing.T) {
	ctx := t.Context()
	f := newPairFixture(t)
	f.installed, f.read = []string{kleinCompact}, true
	controller, err := DefaultPyTorchController(f.j)
	if err != nil {
		t.Fatal(err)
	}
	writeApprovedPyTorchModel(t, controller, false)
	program := filepath.Join(t.TempDir(), "inventoryd.exe")
	usePictureStoreProgram(t, program)
	registry := &configureStoreRegistry{engine: f.before, declarer: filepath.Join(filepath.Dir(program), "Abstraction Panel.exe")}
	setupEngineRegistry = func(context.Context) (engineRegistry, error) { return registry, nil }
	status, err := controller.Configure(ctx, false, nil)
	if err == nil || !strings.Contains(err.Error(), "registration disabled (operator)") ||
		status.Ready || status.ProviderConfigured || status.ProviderConfiguring {
		t.Fatalf("Configure after concurrent turn-off: Ready %t, configured %t, configuring %t, error %v",
			status.Ready, status.ProviderConfigured, status.ProviderConfiguring, err)
	}
	if registry.revision != "checked" || registry.reads != 2 || registry.store == nil ||
		len(f.installs) != 0 || len(f.wakes) != 0 {
		t.Fatalf("store write used %q, reads %d, store present %t, installs %v, wakes %v",
			registry.revision, registry.reads, registry.store != nil, f.installs, f.wakes)
	}
	state, err := f.j.Load(ctx)
	if err != nil || state.PictureStore == nil || state.PictureStore.Confirmed ||
		!sameEngineDeclaration(state.EngineDeclarations[PyTorch], f.before) {
		t.Fatalf("Configure confirmed the store after the engine was turned off or changed its record: %+v, %v", state.PictureStore, err)
	}
}

func TestPyTorchConfigureChecksExistingStoreAfterCatalogueRefresh(t *testing.T) {
	for _, test := range []struct {
		name, wantError string
	}{
		{name: "exact enabled rows"},
		{name: "engine turned off", wantError: "registration disabled (operator)"},
		{name: "store removed", wantError: errPictureStoreRegistrationMissing.Error()},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := t.Context()
			f := newPairFixture(t)
			f.installed, f.read = []string{kleinCompact}, true
			home, err := CurrentHome()
			if err != nil {
				t.Fatal(err)
			}
			config := pictureStoreConfig(home)
			if err := os.MkdirAll(filepath.Dir(config), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(config, []byte("{}"), 0o600); err != nil {
				t.Fatal(err)
			}
			program := filepath.Join(t.TempDir(), "inventoryd.exe")
			usePictureStoreProgram(t, program)
			declarer := filepath.Join(filepath.Dir(program), "Abstraction Panel.exe")
			store := pictureStoreDeclaration(program, config)
			state, err := f.j.Load(ctx)
			if err != nil {
				t.Fatal(err)
			}
			state.PictureStore = &pictureStoreRecord{Declaration: store}
			writePyTorchState(t, f.j, state)
			setupBefore := readPyTorchFixtureFile(t, f.j.Path)
			initial := []fwire.DeclarationStateV2{presenterPictureRow(f.before, declarer), presenterPictureRow(store, declarer)}
			initial[1].State.Readiness, initial[1].State.Accepted = fwire.DeclarationReadinessReady, []string{"store:oa-picture"}
			countPyTorchEngineChecks(t)
			current := slices.Clone(initial)
			switch test.name {
			case "engine turned off":
				current[0].State.Readiness, current[0].State.Why = fwire.DeclarationReadinessDisabled, "operator"
			case "store removed":
				current = current[:1]
			}
			registry := &catalogueChangeRegistry{config: config, initial: initial, current: current}
			setupEngineRegistry = func(context.Context) (engineRegistry, error) { return registry, nil }
			controller, err := DefaultPyTorchController(f.j)
			if err != nil {
				t.Fatal(err)
			}
			writeApprovedPyTorchModel(t, controller, false)
			modelBefore := readPyTorchFixtureFile(t, controller.JournalPath)
			status, err := controller.Configure(ctx, false, nil)
			if test.wantError == "" {
				if err != nil || !status.Ready || !status.ProviderConfigured || status.ProviderConfiguring {
					t.Fatalf("exact readback did not complete Configure: Ready %t, configured %t, configuring %t, error %v",
						status.Ready, status.ProviderConfigured, status.ProviderConfiguring, err)
				}
				confirmed, err := f.j.Load(ctx)
				if err != nil || confirmed.PictureStore == nil || !confirmed.PictureStore.Confirmed ||
					!sameEngineDeclaration(confirmed.PictureStore.Declaration, store) {
					t.Fatalf("Configure did not confirm the exact store: %+v, %v", confirmed.PictureStore, err)
				}
			} else {
				if err == nil || !strings.Contains(err.Error(), test.wantError) || status.Ready ||
					status.ProviderConfigured || status.ProviderConfiguring {
					t.Fatalf("changed readback: Ready %t, configured %t, configuring %t, error %v",
						status.Ready, status.ProviderConfigured, status.ProviderConfiguring, err)
				}
				if !bytes.Equal(setupBefore, readPyTorchFixtureFile(t, f.j.Path)) ||
					!bytes.Equal(modelBefore, readPyTorchFixtureFile(t, controller.JournalPath)) {
					t.Fatal("Configure changed Setup journals after the Registry changed")
				}
			}
			if len(registry.revisions) < 2 || !slices.Equal(registry.revisions[:2], []string{"initial", "refreshed"}) ||
				len(f.installs) != 0 || len(f.wakes) != 0 {
				t.Fatalf("reads across catalogue refresh: %v, installs %v, wakes %v", registry.revisions, f.installs, f.wakes)
			}
		})
	}
}

// The operator's change takes effect at the actual fixed catalogue replacement.
// The embedded nil editor makes every Registry write fail the fixture.
type catalogueChangeRegistry struct {
	engineRegistry
	config           string
	initial, current []fwire.DeclarationStateV2
	revisions        []string
}

func (r *catalogueChangeRegistry) Declarations(context.Context) (fwire.DeclarationListV2, error) {
	data, err := os.ReadFile(r.config)
	if err != nil {
		return fwire.DeclarationListV2{}, err
	}
	page := fwire.DeclarationListV2{Outcome: fwire.DeclarationListOutcomePage, Revision: "refreshed", Declarations: slices.Clone(r.current)}
	if bytes.Equal(data, []byte("{}")) {
		page.Revision, page.Declarations = "initial", slices.Clone(r.initial)
	}
	r.revisions = append(r.revisions, page.Revision)
	return wirePage(page)
}

func TestPyTorchConfigureRefusesMissingRecordedStoreProgram(t *testing.T) {
	for _, test := range []struct {
		name      string
		confirmed bool
	}{{name: "unconfirmed"}, {name: "confirmed", confirmed: true}} {
		t.Run(test.name, func(t *testing.T) {
			ctx := t.Context()
			f := newPairFixture(t)
			f.installed = []string{kleinCompact}
			home, err := CurrentHome()
			if err != nil {
				t.Fatal(err)
			}
			state, err := f.j.Load(ctx)
			if err != nil {
				t.Fatal(err)
			}
			program := filepath.Join(t.TempDir(), "inventoryd.exe")
			state.PictureStore = &pictureStoreRecord{Declaration: pictureStoreDeclaration(program, pictureStoreConfig(home)), Confirmed: test.confirmed}
			writePyTorchState(t, f.j, state)
			usePictureStoreProgram(t, "")
			controller, err := DefaultPyTorchController(f.j)
			if err != nil {
				t.Fatal(err)
			}
			writeApprovedPyTorchModel(t, controller, false)
			setupBefore := readPyTorchFixtureFile(t, f.j.Path)
			modelBefore := readPyTorchFixtureFile(t, controller.JournalPath)
			status, err := controller.Configure(ctx, false, nil)
			if err == nil || !strings.Contains(err.Error(), "the installed picture store program is unavailable") ||
				status.Ready || status.ProviderConfigured || status.ProviderConfiguring {
				t.Fatalf("missing store program: Ready %t, configured %t, configuring %t, error %v",
					status.Ready, status.ProviderConfigured, status.ProviderConfiguring, err)
			}
			if !bytes.Equal(setupBefore, readPyTorchFixtureFile(t, f.j.Path)) ||
				!bytes.Equal(modelBefore, readPyTorchFixtureFile(t, controller.JournalPath)) ||
				f.registry.declares != 0 || len(*f.events) != 0 || len(f.installs) != 0 || len(f.wakes) != 0 {
				t.Fatal("Configure changed Setup journals, Registry, or provider with no installed store program")
			}
		})
	}
}

// Every Registry read after Declare reports a different revision and the
// engine the operator turned off while the first store was being registered.
type configureStoreRegistry struct {
	engineRegistry
	engine   fwire.DeclarationWithExtensions
	store    *fwire.DeclarationWithExtensions
	declarer string
	reads    int
	revision string
}

func (r *configureStoreRegistry) Declarations(context.Context) (fwire.DeclarationListV2, error) {
	r.reads++
	page := fwire.DeclarationListV2{Outcome: fwire.DeclarationListOutcomePage, Revision: "checked",
		Declarations: []fwire.DeclarationStateV2{presenterPictureRow(r.engine, r.declarer)}}
	if r.store != nil {
		page.Revision = "changed"
		page.Declarations[0].State.Readiness = fwire.DeclarationReadinessDisabled
		page.Declarations[0].State.Why = "operator"
		page.Declarations = append(page.Declarations, presenterPictureRow(*r.store, r.declarer))
	}
	return wirePage(page)
}

func (r *configureStoreRegistry) Declare(_ context.Context, revision string, declaration fwire.DeclarationWithExtensions) (fwire.DeclarationChange, error) {
	r.revision = revision
	r.store = &declaration
	return fwire.DeclarationChange{Outcome: fwire.DeclarationEditOutcomeApplied}, nil
}

func usePictureStoreProgram(t *testing.T, program string) {
	t.Helper()
	old := installedPictureStoreProgram
	installedPictureStoreProgram = func() (string, error) { return program, nil }
	t.Cleanup(func() { installedPictureStoreProgram = old })
}

func readPyTorchFixtureFile(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func writeApprovedPyTorchModel(t *testing.T, controller ModelController, configured bool) ModelState {
	t.Helper()
	// Keep the reviewed file layout and the real PyTorch staging callback.
	// Local stand-ins supply the bytes and pins for its path and digest checks.
	plan := controller.Plan
	plan.Assets = slices.Clone(plan.Assets)
	state := ModelState{PlanID: plan.ID, Approved: true, ProviderConfigured: configured, Effects: make(map[string]ModelEffect)}
	for i := range plan.Assets {
		asset := &plan.Assets[i]
		data := []byte("fixture model " + asset.ID)
		sum := sha256.Sum256(data)
		asset.Download.Bytes, asset.Download.SHA256 = int64(len(data)), hex.EncodeToString(sum[:])
		path := asset.reviewedStagePath(controller.StageDir)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		state.Effects[asset.ID] = ModelEffect{Phase: Verified, StagedPath: path}
	}
	raw, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(controller.JournalPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return state
}
