package setup

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"testing"
	"time"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
)

// Test 33 exercises Setup's installed-package guard, fixed config writer,
// current inventory checks and engine registration order. Native startup
// and permission acceptance are separately qualified with an installed build.
func TestConfigureColdPictureStoreRefreshesBeforeProviderStage(t *testing.T) {
	for _, scenario := range []struct {
		name        string
		saved       bool
		resuming    bool
		first       bool
		zImage      bool
		blocked     bool
		refused     bool
		warming     bool
		lostReplace bool
		engineState string
		intentFault string
	}{
		{name: "first Configure"},
		{name: "saved model the 0.9.0 registration leaves out", saved: true},
		{name: "interrupted Configure", resuming: true},
		{name: "first PyTorch declaration", first: true},
		{name: "saved model the 0.9.0 registration serves", saved: true, zImage: true},
		{name: "disabled store", blocked: true},
		{name: "refused source", resuming: true, refused: true},
		{name: "store still starting", resuming: true, warming: true},
		{name: "saved with disabled engine", saved: true, engineState: "disabled"},
		{name: "saved with held engine", saved: true, engineState: "held"},
		{name: "saved with changed engine", saved: true, engineState: "changed"},
		{name: "recorded replacement differs from live row", saved: true, lostReplace: true, engineState: "changed"},
		{name: "saved engine held during inventory check", saved: true, engineState: "held during inventory"},
		{name: "saved with missing engine", saved: true, engineState: "missing"},
		{name: "legacy next row without an intent", saved: true, engineState: "unproven next"},
		{name: "older Panel rewrote the journal", saved: true, engineState: "older rewrite"},
		{name: "unreadable replacement intent", saved: true, engineState: "unreadable intent"},
		{name: "replacement without an owned prior", saved: true, lostReplace: true, intentFault: "missing owned prior"},
		{name: "replacement with a zero owned prior", saved: true, lostReplace: true, intentFault: "zero prior"},
		{name: "replacement with an incomplete intent", saved: true, lostReplace: true, intentFault: "missing prior"},
		{name: "replacement has another engine as its prior", saved: true, lostReplace: true, intentFault: "wrong prior"},
		{name: "replacement without a successor", saved: true, lostReplace: true, intentFault: "missing next"},
		{name: "replacement names another engine", saved: true, lostReplace: true, intentFault: "wrong next"},
		{name: "saved with applied replacement", saved: true, lostReplace: true},
		{name: "interrupted with applied replacement", resuming: true, lostReplace: true},
		{name: "applied replacement with a refused store", saved: true, lostReplace: true, refused: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			ctx := t.Context()
			f := newPairFixture(t)
			home, err := CurrentHome()
			if err != nil {
				t.Fatal(err)
			}
			storeProgram := filepath.Join(t.TempDir(), "inventoryd.exe")
			if err := os.WriteFile(storeProgram, []byte("inert image"), 0o600); err != nil {
				t.Fatal(err)
			}
			config := pictureStoreConfig(home)
			if err := os.MkdirAll(filepath.Dir(config), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(config, []byte("{}"), 0o600); err != nil {
				t.Fatal(err)
			}
			store := pictureStoreDeclaration(storeProgram, config)
			state, err := f.j.Load(ctx)
			if err != nil {
				t.Fatal(err)
			}
			state.PictureStore = &pictureStoreRecord{Declaration: store}
			if scenario.first {
				delete(state.EngineDeclarations, PyTorch)
				f.registry.declaration = nil
			}
			hasIntent := scenario.lostReplace || scenario.engineState == "older rewrite" || scenario.engineState == "unreadable intent"
			if hasIntent || scenario.engineState == "unproven next" {
				applied, err := pyTorchDeclaration090At(f.a, []string{kleinFull, kleinCompact})
				if err != nil {
					t.Fatal(err)
				}
				f.registry.declaration = &applied
				if hasIntent {
					state.Replacement = &engineReplacement{Prior: f.before, Next: applied}
				}
			}
			switch scenario.intentFault {
			case "wrong prior":
				state.Replacement.Prior.Declaration.Name = "different-engine"
				state.EngineDeclarations[PyTorch] = state.Replacement.Prior
			case "wrong next":
				state.Replacement.Next.Declaration.Name = "different-engine"
			}
			switch scenario.engineState {
			case "disabled":
				f.registry.readiness, f.registry.why = fwire.DeclarationReadinessDisabled, "operator"
			case "held":
				f.registry.readiness, f.registry.why = fwire.DeclarationReadinessNotReady, "held"
			case "changed":
				changed, err := pyTorchDeclaration090At(f.a, []string{kleinFull})
				if err != nil {
					t.Fatal(err)
				}
				f.registry.declaration = &changed
			case "missing":
				f.registry.declaration = nil
			}
			writePyTorchState(t, f.j, state)
			original, err := os.ReadFile(f.j.Path)
			if err != nil {
				t.Fatal(err)
			}
			if hasIntent {
				// The earlier Panel decoded its journal as a fixed JSON
				// struct, which skips fields it does not recognize.
				var earlier struct {
					EngineDeclarations map[AppID]fwire.DeclarationWithExtensions `json:"engine_declarations"`
				}
				if err := json.Unmarshal(original, &earlier); err != nil || !reflect.DeepEqual(earlier.EngineDeclarations, state.EngineDeclarations) {
					t.Fatalf("the older Panel could not read the recorded declaration: %v", err)
				}
			}
			fault := scenario.intentFault
			if scenario.engineState == "older rewrite" || scenario.engineState == "unreadable intent" {
				fault = scenario.engineState
			}
			if fault != "" && fault != "wrong prior" && fault != "wrong next" {
				original = rewriteReplacementFixture(t, f.j.Path, original, fault)
			}
			if scenario.lostReplace || scenario.engineState != "" {
				pictureSetsInstalled = func(context.Context, Home) ([]string, error) {
					t.Fatal("Registry evidence opened the model pack loader")
					return nil, nil
				}
			}
			row := presenterPictureRow(store, filepath.Join(filepath.Dir(storeProgram), "Abstraction Panel.exe"))
			refreshed := func() bool {
				catalog, err := loadSetupStoreDocument(config)
				return err == nil && len(catalog.ExtraRoots) == 1 && catalog.ExtraRoots[0].Store == "oa-picture"
			}
			registry := coldPictureRegistry{engineRegistryFake: f.registry, row: row, refreshed: refreshed,
				blocked: scenario.blocked, refused: scenario.refused, warming: scenario.warming}
			savedResolver, savedWait := installedPictureStoreProgram, pictureStoreWait
			installedPictureStoreProgram = func() (string, error) { return storeProgram, nil }
			if scenario.warming {
				pictureStoreWait = 50 * time.Millisecond
			}
			t.Cleanup(func() { installedPictureStoreProgram, pictureStoreWait = savedResolver, savedWait })
			setupEngineRegistry = func(context.Context) (engineRegistry, error) { return &registry, nil }

			// A saved model that the recorded 0.9.0 registration serves keeps
			// it as it is; one it leaves out is not added by a refresh.
			kept := scenario.saved && scenario.zImage && scenario.engineState == "" && !scenario.lostReplace
			leftOut := scenario.saved && !scenario.zImage && scenario.engineState == "" && scenario.intentFault == "" && !scenario.lostReplace
			reads, checks := 0, 0
			pictureStoreRead = func(ctx context.Context) (bool, error) {
				if scenario.blocked || scenario.refused || scenario.warming || !refreshed() {
					t.Fatal("Configure read inventory before the fixed catalogue and accepted row")
				}
				current, err := f.j.Load(ctx)
				if err != nil || current.PictureStore == nil || reads == 0 && current.PictureStore.Confirmed {
					t.Fatalf("unexpected confirmation before current inventory: %+v, %v", current.PictureStore, err)
				}
				reads++
				if scenario.lostReplace && reads <= 2 && !sameEngineDeclaration(current.EngineDeclarations[PyTorch], f.before) {
					t.Fatal("Setup adopted the applied replacement before its current store proof")
				}
				if scenario.engineState == "held during inventory" {
					f.registry.readiness, f.registry.why = fwire.DeclarationReadinessNotReady, "held"
				}
				return readPictureInventorySnapshot(ctx, pictureInventoryList(func(_ context.Context, store, cursor string, _ int64) (content.InventoryPage, error) {
					if store != "oa-picture" {
						t.Fatalf("Configure read another store: %q", store)
					}
					if cursor == "" {
						return content.InventoryPage{Outcome: content.InventoryOutcomePage, Cursor: "current", Continuation: "next",
							Stores: []content.Store{{Name: store, Present: true}}}, nil
					}
					if cursor != "next" {
						t.Fatalf("unexpected continuation: %q", cursor)
					}
					return content.InventoryPage{Outcome: content.InventoryOutcomePage, Cursor: "current", Complete: true}, nil
				}))
			}
			assertConfirmed := func() {
				t.Helper()
				current, err := f.j.Load(ctx)
				if err != nil || current.PictureStore == nil || !current.PictureStore.Confirmed || reads < 2 {
					t.Fatalf("engine edit without a confirmed, current inventory: %+v, %d reads, %v", current.PictureStore, reads, err)
				}
			}
			registry.beforeEngineEdit = func(next fwire.DeclarationWithExtensions) {
				assertConfirmed()
				if scenario.first {
					return
				}
				current, err := f.j.Load(ctx)
				pending := current.Replacement
				if err != nil || pending == nil || !sameEngineDeclaration(pending.Prior, f.before) ||
					!sameEngineDeclaration(pending.Next, next) {
					t.Fatalf("replacement sent before saving its exact intent: %+v, %v", pending, err)
				}
			}
			cli := pyTorchCLI
			pyTorchCLI = func(ctx context.Context, args ...string) error {
				if len(args) >= 4 && slices.Equal(args[:3], []string{"engine", "check", "--set"}) {
					if !kept {
						assertConfirmed()
					}
					checks++
					return nil
				}
				return cli(ctx, args...)
			}

			plan := testOfferPlan("flux2-klein-4b")
			if scenario.zImage {
				for _, offer := range PictureModelOffers(Journal{}, PyTorch) {
					if offer.Plan.Model == zImage {
						plan = offer.Plan
					}
				}
				if plan.Model != zImage {
					t.Fatal("PyTorch Z-Image offer is missing")
				}
			}
			f.installed = []string{kleinCompact, plan.Model}
			controller, err := DefaultPyTorchChoiceController(f.j, plan)
			if err != nil {
				t.Fatal(err)
			}
			writeColdPictureModel(t, controller, scenario.saved, scenario.resuming)
			stages := 0
			stage := controller.StageModel
			controller.StageModel = func(ctx context.Context, root, model string, files map[string]string, progress func(int64, int64) error) error {
				stages++
				current, err := f.j.Load(ctx)
				if err != nil || current.PictureStore == nil || !current.PictureStore.Confirmed || reads != 1 {
					t.Fatalf("provider staging began before current store confirmation: %+v, %d reads, %v", current.PictureStore, reads, err)
				}
				if !refreshed() || f.registry.declares != 0 || len(*f.events) != 0 || len(f.installs) != 0 {
					t.Fatalf("provider staging did not start with the refreshed catalog and original registry: %v, %d declarations, %v, %v",
						refreshed(), f.registry.declares, *f.events, f.installs)
				}
				return stage(ctx, root, model, files, progress)
			}
			status, err := controller.Configure(ctx, false, nil)
			if scenario.engineState == "unreadable intent" {
				current, readErr := os.ReadFile(f.j.Path)
				if err == nil || status.Ready || readErr != nil || !bytes.Equal(current, original) ||
					refreshed() || reads != 0 || stages != 0 || f.registry.declares != 0 || len(*f.events) != 0 {
					t.Fatalf("unreadable intent allowed an effect: refreshed %t, %d reads, %d stages, %v, %v",
						refreshed(), reads, stages, err, readErr)
				}
				return
			}
			final, loadErr := f.j.Load(ctx)
			if loadErr != nil || final.PictureStore == nil {
				t.Fatalf("load final Setup journal: %+v, %v", final.PictureStore, loadErr)
			}
			if kept || leftOut {
				if kept != (err == nil && status.Ready) || f.registry.declares != 0 || len(*f.events) != 0 || len(f.installs) != 0 ||
					!slices.Equal(f.served(), golden090Sets) || !sameEngineDeclaration(final.EngineDeclarations[PyTorch], f.before) {
					t.Fatalf("the 0.9.0 registration changed: ready %t, %v, declarations %d, events %v, served %v",
						status.Ready, err, f.registry.declares, *f.events, f.served())
				}
				return
			}
			if scenario.engineState != "" || scenario.intentFault != "" {
				if scenario.intentFault != "" {
					if !errors.Is(err, errForeignDeclaration) {
						t.Fatalf("Configure did not reject the incomplete replacement intent: %v", err)
					}
					if err := reconcilePyTorchRegistration(ctx, f.j, 0, false); !errors.Is(err, errForeignDeclaration) {
						t.Fatalf("PyTorch reconciliation did not reject the incomplete replacement intent: %v", err)
					}
				}
				changesDuringRead := scenario.engineState == "held during inventory"
				wantReads := 0
				if changesDuringRead {
					wantReads = 1
				}
				current, readErr := os.ReadFile(f.j.Path)
				if err == nil || status.Ready || !status.ProviderConfigured || status.ProviderConfiguring ||
					readErr != nil || !bytes.Equal(current, original) ||
					refreshed() != changesDuringRead || reads != wantReads || stages != 0 || checks != 0 || final.PictureStore.Confirmed ||
					f.registry.declares != 0 || len(*f.events) != 0 {
					t.Fatalf("unusable saved engine: refreshed %t, %d inventory reads, %d stages, store confirmed %t, ready %t, %v",
						refreshed(), reads, stages, final.PictureStore.Confirmed, status.Ready, err)
				}
				return
			}
			if scenario.blocked || scenario.refused || scenario.warming {
				served := golden090Sets
				if scenario.lostReplace {
					served = []string{kleinFull, kleinCompact}
				}
				if err == nil || status.Ready || status.ProviderConfigured != scenario.saved || status.ProviderConfiguring ||
					final.PictureStore.Confirmed || stages != 0 || reads != 0 || checks != 0 || f.registry.declares != 0 || len(*f.events) != 0 ||
					!slices.Equal(f.served(), served) || refreshed() == scenario.blocked ||
					!sameEngineDeclaration(final.EngineDeclarations[PyTorch], f.before) {
					t.Fatalf("unsafe Configure failure: %+v, refreshed %t, %d reads, %d checks, %v", status, refreshed(), reads, checks, err)
				}
				if scenario.refused && !errors.Is(err, errPictureStoreInventory) || scenario.warming && !errors.Is(err, errPictureStoreStarting) {
					t.Fatalf("incorrect failure state: %v", err)
				}
				return
			}
			wantReads, served := 4, pyTorchImageSets()
			if scenario.lostReplace {
				wantReads, served = 3, []string{kleinFull, kleinCompact}
			}
			if err != nil || !status.Ready || !status.ProviderConfigured || status.ProviderConfiguring ||
				!final.PictureStore.Confirmed || !refreshed() || reads < wantReads || checks == 0 ||
				!slices.Equal(f.served(), served) {
				t.Fatalf("Configure did not finish cold inventory recovery: %+v, %d reads, %d checks, %v", status, reads, checks, err)
			}
			if (stages == 1) != !scenario.saved || stages > 1 {
				t.Fatalf("unexpected provider staging calls: %d", stages)
			}
			if scenario.lostReplace {
				if f.registry.declares != 0 || len(*f.events) != 0 || len(f.installs) != 0 || final.Replacement != nil ||
					!sameEngineDeclaration(final.EngineDeclarations[PyTorch], *f.registry.declaration) {
					t.Fatalf("applied replacement did not settle by observation: %d declarations, %v writes, %v staged sets",
						f.registry.declares, *f.events, f.installs)
				}
			} else if scenario.first && (f.registry.declares != 1 || len(*f.events) != 0) ||
				!scenario.first && (f.registry.declares != 0 || !slices.Equal(*f.events, []string{"replace"})) {
				t.Fatalf("unexpected registry writes: %d declarations, %v", f.registry.declares, *f.events)
			}
		})
	}
}

// The generated enums refuse to marshal zero values. These fixtures write
// valid JSON with absent or empty objects to reproduce what decoding sees.
func rewriteReplacementFixture(t *testing.T, path string, raw []byte, fault string) []byte {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	switch fault {
	case "older rewrite":
		// Reproduce the older typed writer dropping the new field.
		delete(fields, "pytorch_replacement")
	case "unreadable intent":
		fields["pytorch_replacement"] = json.RawMessage(`"corrupt intent"`)
	default:
		var intent map[string]json.RawMessage
		if err := json.Unmarshal(fields["pytorch_replacement"], &intent); err != nil {
			t.Fatal(err)
		}
		switch fault {
		case "missing owned prior":
			delete(fields, "engine_declarations")
			delete(intent, "prior")
		case "zero prior":
			fields["engine_declarations"] = json.RawMessage(`{"pytorch":{}}`)
			intent["prior"] = json.RawMessage(`{}`)
		case "missing prior":
			delete(intent, "prior")
		case "missing next":
			delete(intent, "next")
		default:
			t.Fatalf("unknown replacement fixture: %q", fault)
		}
		encoded, err := json.Marshal(intent)
		if err != nil {
			t.Fatal(err)
		}
		fields["pytorch_replacement"] = encoded
	}
	encoded, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	return encoded
}

type coldPictureRegistry struct {
	*engineRegistryFake
	row              fwire.DeclarationStateV2
	refreshed        func() bool
	beforeEngineEdit func(fwire.DeclarationWithExtensions)
	blocked          bool
	refused          bool
	warming          bool
}

func (r *coldPictureRegistry) Declarations(ctx context.Context) (fwire.DeclarationListV2, error) {
	row := r.row
	switch {
	case r.blocked:
		row.State.Readiness, row.State.Why = fwire.DeclarationReadinessDisabled, "operator"
	case r.warming:
		row.State.Readiness, row.State.Why = fwire.DeclarationReadinessStarting, "launched"
	case r.refreshed():
		row.State.Readiness = fwire.DeclarationReadinessReady
		if !r.refused {
			row.State.Accepted = []string{"store:oa-picture"}
		}
	}
	r.pictureStore = &row
	return r.engineRegistryFake.Declarations(ctx)
}

func (r *coldPictureRegistry) Declare(ctx context.Context, revision string, d fwire.DeclarationWithExtensions) (fwire.DeclarationChange, error) {
	r.beforeEngineEdit(d)
	return r.engineRegistryFake.Declare(ctx, revision, d)
}

func (r *coldPictureRegistry) ReplacePinned(ctx context.Context, revision string, d fwire.PinnedDeclaration) (fwire.DeclarationChange, error) {
	r.beforeEngineEdit(fwire.DeclarationWithExtensions{Declaration: d.Declaration, SupportedExtensions: d.SupportedExtensions})
	return r.engineRegistryFake.ReplacePinned(ctx, revision, d)
}

func writeColdPictureModel(t *testing.T, controller ModelController, configured, configuring bool) {
	t.Helper()
	plan := controller.Plan
	plan.Assets = slices.Clone(plan.Assets)
	state := ModelState{PlanID: plan.ID, Approved: true, Effects: make(map[string]ModelEffect),
		ProviderConfigured: configured, ProviderConfiguring: configuring}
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
}

type pictureInventoryList func(context.Context, string, string, int64) (content.InventoryPage, error)

// ListStorePages pages list as the generated list helpers do: a page is
// given, gap restarts, another outcome ends with a ListRefusal.
func (list pictureInventoryList) ListStorePages(store string, limit int64) func(func(content.InventoryPage, error) bool) {
	return func(yield func(content.InventoryPage, error) bool) {
		cursor, held := "", false
		for {
			page, err := list(context.Background(), store, cursor, limit)
			if err != nil {
				yield(content.InventoryPage{}, err)
				return
			}
			switch page.Outcome {
			case content.InventoryOutcomePage:
			case content.InventoryOutcomeGap:
				cursor = ""
				if held {
					held = false
					if !yield(content.InventoryPage{}, &content.ListRestart{}) {
						return
					}
				}
				continue
			default:
				yield(content.InventoryPage{}, &content.ListRefusal{Outcome: page.Outcome.String(), Page: page})
				return
			}
			held = true
			if !yield(page, nil) || page.Complete || page.Continuation == "" {
				return
			}
			cursor = page.Continuation
		}
	}
}

func TestPictureInventoryRejectsChangedSnapshotPage(t *testing.T) {
	result, err := readPictureInventorySnapshot(t.Context(), pictureInventoryList(func(_ context.Context, store, cursor string, _ int64) (content.InventoryPage, error) {
		if cursor == "" {
			return content.InventoryPage{Outcome: content.InventoryOutcomePage, Cursor: "before", Continuation: "next",
				Stores: []content.Store{{Name: store, Present: true}}}, nil
		}
		return content.InventoryPage{Outcome: content.InventoryOutcomePage, Cursor: "after", Complete: true}, nil
	}))
	if result || !errors.Is(err, errPictureStoreInventory) {
		t.Fatalf("changed snapshot accepted: %t, %v", result, err)
	}
}

func TestPictureStoreNeedsStableRegistryAndInventoryPages(t *testing.T) {
	program := filepath.Join(t.TempDir(), "inventoryd.exe")
	if err := os.WriteFile(program, []byte("inert image"), 0o600); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(filepath.Dir(program), "same-image.exe")
	if err := os.Link(program, alias); err != nil {
		t.Fatal(err)
	}
	wanted := pictureStoreDeclaration(program, filepath.Join(filepath.Dir(program), "inventoryd.json"))
	for _, test := range []struct {
		name            string
		revisionChanges int
		snapshotChanges int
		alias           string
		revoke          bool
		wantSnapshots   int
		wantRegistry    int
		wantReady       bool
	}{
		{name: "stable", wantSnapshots: 1, wantRegistry: 2, wantReady: true},
		{name: "registry changes once", revisionChanges: 1, wantSnapshots: 2, wantRegistry: 4, wantReady: true},
		{name: "registry changes twice", revisionChanges: 2, wantSnapshots: 2, wantRegistry: 4},
		{name: "continuation changes once", snapshotChanges: 1, wantSnapshots: 2, wantRegistry: 4, wantReady: true},
		{name: "continuation changes twice", snapshotChanges: 2, wantSnapshots: 2, wantRegistry: 4},
		{name: "permission revoked at the same revision", revoke: true, wantSnapshots: 1, wantRegistry: 3},
		{name: "same file under another name", alias: alias, wantSnapshots: 2, wantRegistry: 4, wantReady: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			row := presenterPictureRow(wanted, filepath.Join(filepath.Dir(program), "Abstraction Panel.exe"))
			row.State.Readiness = fwire.DeclarationReadinessReady
			row.State.Accepted = []string{"store:oa-picture"}
			registry := presenterPictureRegistry{page: fwire.DeclarationListV2{
				Outcome: fwire.DeclarationListOutcomePage, Revision: "original", Declarations: []fwire.DeclarationStateV2{row},
			}}
			prior := pictureStoreRead
			t.Cleanup(func() { pictureStoreRead = prior })
			snapshots, pages := 0, 0
			pictureStoreRead = func(ctx context.Context) (bool, error) {
				snapshots++
				if snapshots <= test.revisionChanges {
					registry.page.Revision = strconv.Itoa(snapshots)
				}
				if snapshots == 1 && test.alias != "" {
					registry.page.Declarations[0].State.Declaration.Program = test.alias
				}
				if test.revoke {
					registry.page.Declarations[0].State.Accepted = nil
				}
				return readPictureInventorySnapshot(ctx, pictureInventoryList(func(_ context.Context, store, cursor string, _ int64) (content.InventoryPage, error) {
					pages++
					if cursor == "" {
						return content.InventoryPage{Outcome: content.InventoryOutcomePage, Cursor: "snapshot", Continuation: "next",
							Stores: []content.Store{{Name: store, Present: true}}}, nil
					}
					revision := "snapshot"
					if snapshots <= test.snapshotChanges {
						revision = "changed"
					}
					return content.InventoryPage{Outcome: content.InventoryOutcomePage, Cursor: revision, Complete: true}, nil
				}))
			}
			page, err := checkCurrentPictureStore(t.Context(), &registry, wanted)
			if (err == nil) != test.wantReady || snapshots != test.wantSnapshots || pages != 2*snapshots || registry.reads != test.wantRegistry {
				t.Fatalf("store check: %d snapshots, %d pages, %d registry reads, %v", snapshots, pages, registry.reads, err)
			}
			if test.wantReady && (page.Revision != registry.page.Revision || !samePictureStoreDeclaration(
				fwire.DeclarationWithExtensions{Declaration: page.Declarations[0].State.Declaration, SupportedExtensions: page.Declarations[0].SupportedExtensions}, wanted)) {
				t.Fatalf("store proof returned another declaration or revision: %+v", page)
			}
		})
	}
}

func TestPictureStoreUsesCurrentInstalledDeclarationAfterMove(t *testing.T) {
	for _, test := range []struct {
		name string
		old  bool
	}{
		{name: "runtime repaired the old path"},
		{name: "old program still listed", old: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := t.Context()
			journal, state, _, _, _ := pyTorchFixture(t)
			home, err := CurrentHome()
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(pictureStoreRoot(home), 0o700); err != nil {
				t.Fatal(err)
			}
			oldProgram := filepath.Join(t.TempDir(), "inventoryd.exe")
			newProgram := filepath.Join(t.TempDir(), "inventoryd.exe")
			for _, file := range []string{oldProgram, newProgram} {
				if err := os.WriteFile(file, []byte("same bytes, distinct files"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			old := pictureStoreDeclaration(oldProgram, pictureStoreConfig(home))
			wanted := pictureStoreDeclaration(newProgram, pictureStoreConfig(home))
			observed := wanted
			if test.old {
				observed = old
			} else if runtime.GOOS == "windows" {
				observed.Declaration.Program = filepath.Join(filepath.Dir(newProgram), "INVENTORYD.EXE")
			}
			state.PictureStore = &pictureStoreRecord{Declaration: old, Confirmed: true}
			writePyTorchState(t, journal, state)
			row := presenterPictureRow(observed, filepath.Join(filepath.Dir(newProgram), "Abstraction Panel.exe"))
			row.State.Readiness = fwire.DeclarationReadinessReady
			row.State.Accepted = []string{"store:oa-picture"}
			registry := &presenterPictureRegistry{page: fwire.DeclarationListV2{
				Outcome: fwire.DeclarationListOutcomePage, Revision: "revision", Declarations: []fwire.DeclarationStateV2{row},
			}}
			oldRegistry, oldRead := setupEngineRegistry, pictureStoreRead
			t.Cleanup(func() { setupEngineRegistry, pictureStoreRead = oldRegistry, oldRead })
			setupEngineRegistry = func(context.Context) (engineRegistry, error) { return registry, nil }
			reads := 0
			pictureStoreRead = func(ctx context.Context) (bool, error) {
				reads++
				saved, err := journal.Load(ctx)
				if err != nil || saved.PictureStore == nil || !saved.PictureStore.Confirmed ||
					!samePictureStoreDeclaration(saved.PictureStore.Declaration, old) {
					t.Fatalf("the old receipt changed before inventory read: %+v, %v", saved.PictureStore, err)
				}
				return true, nil
			}
			err = registerPictureStoreAt(ctx, journal, home, newProgram, nil)
			expected, wantReads := wanted, 1
			if test.old {
				expected, wantReads = old, 0
				if !errors.Is(err, errPictureStoreRegistrationChanged) {
					t.Fatalf("the old file qualified at the new location: %v", err)
				}
				if _, err := os.Lstat(pictureStoreConfig(home)); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("the refused row touched the fixed configuration: %v", err)
				}
			} else if err != nil {
				t.Fatalf("the repaired registration was refused: %v", err)
			}
			saved, err := journal.Load(ctx)
			if err != nil || saved.PictureStore == nil || !saved.PictureStore.Confirmed ||
				!samePictureStoreDeclaration(saved.PictureStore.Declaration, expected) || reads != wantReads {
				t.Fatalf("unexpected store receipt: %+v, %d reads, %v", saved.PictureStore, reads, err)
			}
		})
	}
}
