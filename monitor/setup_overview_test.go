package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// stubOverviewMachine keeps a test's overview off this PC: no setup
// step journal and no agent program.
func stubOverviewMachine(t *testing.T) {
	t.Helper()
	step := setupOverviewStep
	present := integrationAgentPresent
	states := appStates
	t.Cleanup(func() {
		appStates = states
		setupOverviewStep = step
		integrationAgentPresent = present
	})
	setupOverviewStep = func(*servicePanel, context.Context) setup.StepState { return setup.StepState{} }
	integrationAgentPresent = func(context.Context, string) bool { return false }
	appStates = func(context.Context) ([]applications.ApplicationConnection, error) {
		return nil, errors.New("the runtime serves no app states")
	}
}

func readOverview(t *testing.T, p *servicePanel) setupOverview {
	t.Helper()
	got := installHandlerFor(p.handler("setup-test-key"))("GET", "/setup/overview", "")
	if got.Code != http.StatusOK {
		t.Fatalf("GET /setup/overview: %d %s", got.Code, got.Body.String())
	}
	var overview setupOverview
	if err := json.Unmarshal(got.Body.Bytes(), &overview); err != nil {
		t.Fatal(err)
	}
	return overview
}

// The overview offers only pinned rows and the coding model's facts.
func TestSetupOverviewOffersPinnedRows(t *testing.T) {
	stubOverviewMachine(t)
	journal := setup.Journal{Path: filepath.Join(t.TempDir(), "plan.json")}
	p := &servicePanel{setupJournal: &journal}
	overview := readOverview(t, p)
	if slices.Contains(overview.Offered, "opencode") {
		t.Fatalf("an app is offered as a Setup row: %v", overview.Offered)
	}
	if overview.Version == "" || overview.CodingModel.Title != "Qwen4 35B" || overview.CodingModel.Installed {
		t.Fatalf("version or coding model facts: %+v", overview)
	}
}

// The coding model is installed when the setup step set it up as the
// account's chat default and ModelHost still hosts it; a model the person
// removed from OA, or one that left ModelHost by any other way, is not.
func TestSetupOverviewCodingModelFollowsTheSetupStep(t *testing.T) {
	stubOverviewMachine(t)
	journal := setup.Journal{Path: filepath.Join(t.TempDir(), "plan.json")}
	plan := setup.CodingModelPlan()
	earlier, ok := setup.CodingModelPlanByID("66bd7252ddae9808c545e9458b8edb7f856f37c9db4f7f09c13613059f1df472")
	if !ok || earlier.Title != "Qwen3.6 35B" {
		t.Fatalf("the 0.9.0 coding plan: %+v", earlier)
	}
	var folder []modelHostChatModel
	var hosted []modelHostHostedEntry
	for i, held := range []setup.ModelPlan{plan, earlier} {
		object := fmt.Sprintf("object-%d", i)
		pin := held.Assets[0].Download
		folder = append(folder, modelHostChatModel{ID: object, Store: "models", Digest: "sha256:" + pin.SHA256, Size: pin.Bytes})
		hosted = append(hosted, modelHostHostedEntry{Store: "models", Object: object, Content: stepModelContent(held)})
	}
	p := &servicePanel{setupJournal: &journal, codingController: &setup.ModelController{Plan: &plan},
		stepModelFolder: func(context.Context) (string, []modelHostChatModel, error) { return "models", folder, nil },
		modelHostOA: func(_ context.Context, args ...string) ([]byte, error) {
			if !slices.Contains(args, "hosts") {
				return nil, fmt.Errorf("unexpected command %v", args)
			}
			return json.Marshal(hosted)
		}}
	var step setup.StepState
	if err := json.Unmarshal([]byte(`{"phase":"ready","title":"Another title","family":"qwen4-35b-a3b"}`), &step); err != nil {
		t.Fatal(err)
	}
	if !step.Ready() {
		t.Fatal("the fixture step is not ready")
	}
	setupOverviewStep = func(*servicePanel, context.Context) setup.StepState { return step }
	if got := readOverview(t, p).CodingModel; !got.Installed {
		t.Fatalf("a model the step set up: %+v", got)
	}
	// The step's pick is matched by family or plan, never by its title.
	other := step
	other.Family = "another-model"
	setupOverviewStep = func(*servicePanel, context.Context) setup.StepState { return other }
	if got := readOverview(t, p).CodingModel; got.Installed {
		t.Fatalf("another family reads as the coding model: %+v", got)
	}
	setupOverviewStep = func(*servicePanel, context.Context) setup.StepState { return step }
	step.RemovedFromOA = true
	if got := readOverview(t, p).CodingModel; got.Installed {
		t.Fatalf("a model removed from OA still reads installed: %+v", got)
	}
	step.RemovedFromOA = false
	kept := hosted
	hosted = hosted[1:]
	if got := readOverview(t, p).CodingModel; got.Installed {
		t.Fatalf("a model ModelHost no longer hosts still reads installed: %+v", got)
	}
	hosted = kept
	// A machine set up by 0.9.0 approved the Qwen3.6 plan; until Qwen4
	// replaces it, the overview names Qwen3.6 as its installed coding model.
	// 66bd7252... is the coding plan ID 0.9.0 recorded in step.json.
	upgraded := setup.StepState{Progress: "ready", Family: "qwen3.6-35b-a3b", ModelPlanID: earlier.ID}
	if !upgraded.Ready() {
		t.Fatal("the upgraded fixture step is not ready")
	}
	setupOverviewStep = func(*servicePanel, context.Context) setup.StepState { return upgraded }
	if got := readOverview(t, p).CodingModel; !got.Installed || got.Title != "Qwen3.6 35B" || got.ID != earlier.ID {
		t.Fatalf("an upgraded machine's Qwen3.6 coding model: %+v", got)
	}
}

// Engines are the upstream engines OA ships or adopts, each with the
// capabilities it serves for OA (architect ruling 2026-11-09, option c):
// three on a computer the Diffusers entry supports, two elsewhere, and no
// row or caption names a runtime. They list in the order image@1 asks them
// (product.EngineRank): llama.cpp, then Diffusers and Lemonade.
func TestSetupEnginesAreTheUpstreamEngines(t *testing.T) {
	facts := setupInstalledEngineOverview
	t.Cleanup(func() { setupInstalledEngineOverview = facts })
	setupInstalledEngineOverview = func(_ context.Context, _ setup.Journal, engine setup.AppID) (bool, bool) {
		return engine == setup.SelectionEngine, engine == setup.SelectionEngine
	}
	catalog := setup.NewCatalog()
	journal := setup.Journal{Path: filepath.Join(t.TempDir(), "plan.json")}
	rows := func(offered ...setup.AppID) []string {
		var out []string
		for _, e := range setupEngines(context.Background(), catalog, journal, offered) {
			if strings.Contains(e.Title+e.Caption, "PyTorch") || strings.Contains(e.Title+e.Caption, "ROCm") {
				t.Fatalf("an engine row names a runtime: %+v", e)
			}
			if e.Ready != (e.Kind == "provider" && e.ID == setup.SelectionEngine) {
				t.Fatalf("unexpected engine readiness: %+v", e)
			}
			if e.CanRemove {
				t.Fatalf("unexpected engine removal capability: %+v", e)
			}
			out = append(out, e.Title+" — "+e.Caption+" ("+e.Kind+")")
		}
		return out
	}
	want := []string{"llama.cpp — Chat and embeddings (included)", "Diffusers Image — Pictures (package)",
		"Lemonade Image — Pictures, transcription and speech (provider)"}
	if got := rows(setup.AppID("comfyui"), setup.PyTorch); !slices.Equal(got, want) {
		t.Fatalf("on gfx1151:\n%s", strings.Join(got, "\n"))
	}
	if got := rows(); !slices.Equal(got, []string{want[0], want[2]}) {
		t.Fatalf("elsewhere:\n%s", strings.Join(got, "\n"))
	}
	setupInstalledEngineOverview = func(context.Context, setup.Journal, setup.AppID) (bool, bool) { return false, false }
	if got := rows(); !slices.Equal(got, []string{want[0]}) {
		t.Fatalf("without the core's Lemonade provider:\n%s", strings.Join(got, "\n"))
	}
}

// An engine row carries the state of the engine's own installer
// (installer/engines): a missing program names the installer and its release
// page.
func TestSetupEngineRowsCarryTheirInstaller(t *testing.T) {
	facts, adapter := setupInstalledEngineOverview, setupEngineAdapter
	t.Cleanup(func() { setupInstalledEngineOverview, setupEngineAdapter = facts, adapter })
	setupInstalledEngineOverview = func(_ context.Context, _ setup.Journal, engine setup.AppID) (bool, bool) {
		return engine == setup.SelectionEngine, false
	}
	read := map[setup.AppID]int{}
	setupEngineAdapter = func(engine setup.AppID) (setup.FeatureStatus, error) {
		read[engine]++
		installer, _ := setup.EngineInstallerOf(engine)
		if engine == setup.PyTorch {
			return setup.FeatureStatus{}, errors.New("unreadable")
		}
		return setup.FeatureStatus{Reason: "Install OpenAbstractions for " + installer.Title + " from its own installer.", Download: installer.Download}, nil
	}
	catalog := setup.NewCatalog()
	journal := setup.Journal{Path: filepath.Join(t.TempDir(), "plan.json")}
	rows := map[setup.AppID]setupEngine{}
	for _, e := range setupEngines(context.Background(), catalog, journal, []setup.AppID{setup.PyTorch}) {
		rows[e.ID] = e
	}
	selection := rows[setup.SelectionEngine].Adapter
	if selection == nil || selection.Installed || selection.Download != "https://github.com/openabstractions/abstraction-provider-lemonade/releases/latest" ||
		selection.Reason != "Install OpenAbstractions for Lemonade Image from its own installer." {
		t.Fatalf("Lemonade row adapter = %+v", selection)
	}
	if rows[setup.PyTorch].Adapter != nil || read[setup.PyTorch] != 1 {
		t.Fatalf("PyTorch (unreadable) row = %+v; reads %v", rows[setup.PyTorch], read)
	}
}

// On Windows x64 the release pins Lemonade's engine package: the overview
// offers it with a tick, and on a computer without it the package reads
// offered and not installed, even where the core's adapter is present.
func TestSetupOverviewOffersThePinnedSelectionProviderEngine(t *testing.T) {
	if runtime.GOOS != "windows" || runtime.GOARCH != "amd64" {
		t.Skip("the release pins Lemonade's package for Windows x64")
	}
	stubOverviewMachine(t)
	facts := setupInstalledEngineOverview
	t.Cleanup(func() { setupInstalledEngineOverview = facts })
	setupInstalledEngineOverview = func(_ context.Context, _ setup.Journal, engine setup.AppID) (bool, bool) {
		if engine == setup.SelectionEngine {
			t.Fatal("an offered engine should not probe its installed-provider fallback")
		}
		return false, false
	}
	journal := setup.Journal{Path: filepath.Join(t.TempDir(), "plan.json")}
	p := &servicePanel{setupJournal: &journal}
	overview := readOverview(t, p)
	if !slices.Contains(overview.Offered, setup.SelectionEngine) {
		t.Fatalf("Lemonade's pinned package is not offered: %v", overview.Offered)
	}
	if _, ok := overview.Installed["lemonade-engine"]; ok {
		t.Fatalf("Lemonade reads installed with no package on this PC: %+v", overview.Installed)
	}
	row := slices.IndexFunc(overview.Engines, func(e setupEngine) bool { return e.ID == setup.SelectionEngine })
	if row < 0 || overview.Engines[row].Kind != "package" || overview.Engines[row].Title != "Lemonade Image" || overview.Engines[row].Ready || overview.Engines[row].CanRemove {
		t.Fatalf("Lemonade's Engines row: %+v", overview.Engines)
	}
	plan, err := journal.Catalog().Plan([]setup.AppID{setup.SelectionEngine})
	if err != nil || !plan.Preparable {
		t.Fatalf("Lemonade cannot be installed: %+v, %v", plan, err)
	}
}

// /setup/overview answers only a keyed GET: a POST and a request without
// the Panel key are refused.
func TestSetupOverviewRefusesPostAndUnkeyedRequests(t *testing.T) {
	stubOverviewMachine(t)
	journal := setup.Journal{Path: filepath.Join(t.TempDir(), "plan.json")}
	handler := (&servicePanel{setupJournal: &journal}).handler("setup-test-key")
	if got := installHandlerFor(handler)("POST", "/setup/overview", "{}"); got.Code == http.StatusOK {
		t.Fatalf("POST /setup/overview: %d %s", got.Code, got.Body.String())
	}
	req := httptest.NewRequest("GET", "/setup/overview", nil)
	req.Host = "127.0.0.1"
	got := httptest.NewRecorder()
	handler.ServeHTTP(got, req)
	if got.Code == http.StatusOK || strings.Contains(got.Body.String(), "picture_models") {
		t.Fatalf("GET without the Panel key: %d %s", got.Code, got.Body.String())
	}
}

// The coding model is needed by an app whose declared official program is on
// this PC, under its release's title, and by no other.
func TestSetupCodingNeededByFollowsTheDeclaredProgram(t *testing.T) {
	saved := officialProgramPresent
	t.Cleanup(func() { officialProgramPresent = saved })
	present := map[string]bool{"Programs/Fixture/fixture.exe": true}
	officialProgramPresent = func(o setup.OfficialProgram) bool { return present[o.LocalAppData] }
	catalog := setup.NewCatalog()
	catalog.IntegrationReleases = []setup.IntegrationRelease{{App: "fixture-agent", Title: "Fixture"}, {App: "other-agent", Title: "Other"}, {App: "plain-app", Title: "Plain"}}
	catalog = catalog.WithDeclaredHosts(map[setup.AppID]setup.OfficialProgram{
		"fixture-agent": {LocalAppData: "Programs/Fixture/fixture.exe"},
		"other-agent":   {LocalAppData: "Programs/Other/other.exe"},
	})
	if got := setupCodingNeededBy(catalog); !slices.Equal(got, []string{"Fixture"}) {
		t.Fatalf("coding needed by %v", got)
	}
}
