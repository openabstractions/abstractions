package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// The model page of each picture engine reads the same, byte for byte, as
// recorded in testdata/setup_engine_words.golden: its status, a configure
// that makes the model ready, the picture default written, and which
// component phases count as an installed engine and a same-root retry.
// OA_WRITE_GOLDEN=1 records the file again.
func TestPictureEnginePagesReadAsRecorded(t *testing.T) {
	// The recorded pages hold the engine plans reviewed for Windows.
	if runtime.GOOS != "windows" {
		t.Skip("not run: the recorded picture engine pages are Windows plans")
	}
	var out strings.Builder
	for _, engine := range []setup.AppID{setup.SelectionEngine, setup.TheNoise, setup.PyTorch} {
		out.WriteString(engineModelPage(t, engine))
		out.WriteString(engineJournalPages(t, engine))
		for _, phase := range []setup.Phase{setup.Pending, setup.Staged, setup.Checked, setup.Installed} {
			for _, key := range []string{"", "root-key"} {
				for _, removing := range []bool{false, true} {
					effect := setup.Effect{Phase: phase, ComponentRootKey: key, Removing: removing}
					id := string(engine) + "-engine"
					status := setupPanelStatus{Status: setup.Status{Components: []setup.ComponentStatus{{ID: id, Effect: effect}}}}
					fmt.Fprintf(&out, "%s %s key=%q removing=%v installed=%v retry=%v\n", engine, phase, key, removing,
						installedSetupEngine(status, engine), setupSameRootRetry(id, effect))
				}
			}
		}
	}
	golden := filepath.Join("testdata", "setup_engine_words.golden")
	if os.Getenv("OA_WRITE_GOLDEN") == "1" {
		if err := os.WriteFile(golden, []byte(out.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if out.String() != string(want) {
		t.Fatalf("the picture engine pages changed:\n%s", out.String())
	}
}

func engineModelPage(t *testing.T, engine setup.AppID) string {
	t.Helper()
	j := setup.Journal{Path: filepath.Join(t.TempDir(), "plan.json")}
	plan, err := j.Catalog().Plan([]setup.AppID{engine})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := j.SavePlan(context.Background(), plan); err != nil {
		t.Fatal(err)
	}
	model, ok := setup.StarterPictureModel(setup.Journal{}, engine)
	if !ok {
		t.Fatalf("no starter plan for %s", engine)
	}
	controller := &readyingController{setupModelControllerFake{status: setup.ModelStatus{Plan: model, Approved: true}, disk: setup.ModelDiskStatus{Enough: true}}}
	for _, asset := range model.Assets {
		controller.status.Assets = append(controller.status.Assets, setup.ModelAssetStatus{ID: asset.ID, Phase: setup.Verified})
	}
	var defaults []string
	previous := setupImageDefault
	setupImageDefault = func(_ context.Context, name string) error { defaults = append(defaults, name); return nil }
	t.Cleanup(func() { setupImageDefault = previous })
	panel := &servicePanel{setupJournal: &j, modelController: controller, engineControllers: map[setup.AppID]setupModelController{engine: controller},
		setupFeatureCheck: func() (setup.FeatureStatus, error) { return setup.FeatureStatus{Installed: true, Available: true}, nil }}
	h := panel.handler("setup-test-key")
	get := func() string {
		req := httptest.NewRequest("GET", "/setup/model?engine="+string(engine), nil)
		req.Host = "127.0.0.1"
		req.Header.Set("X-Panel-Key", "setup-test-key")
		got := httptest.NewRecorder()
		h.ServeHTTP(got, req)
		return fmt.Sprintf("%d %s", got.Code, strings.TrimSpace(got.Body.String()))
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s status %s\n", engine, get())
	raw, _ := json.Marshal(setupModelRequest{Engine: engine, PlanID: model.ID, SetupPlanID: plan.ID})
	configured := panelPost(t, h, "/setup/model/configure", string(raw))
	fmt.Fprintf(&b, "%s configure %d %s\n", engine, configured.Code, strings.TrimSpace(configured.Body.String()))
	fmt.Fprintf(&b, "%s after %s\n", engine, get())
	fmt.Fprintf(&b, "%s defaults %q\n", engine, defaults)
	return b.String()
}

// engineJournalPages reads engine's model page over prepared model journals:
// the starter with the picture default still to write and with it written,
// and for PyTorch the full-precision set in both states. A PyTorch page
// opens its controller from the journals, as the installed Panel does.
func engineJournalPages(t *testing.T, engine setup.AppID) string {
	t.Helper()
	plans := []setup.ModelPlan{}
	if model, ok := setup.StarterPictureModel(setup.Journal{}, engine); ok {
		plans = append(plans, model)
	}
	if engine == setup.PyTorch {
		plans = append(plans, pyTorchTestPlan("flux2-klein-4b"))
	}
	var b strings.Builder
	for _, model := range plans {
		for _, written := range []bool{false, true} {
			personFolders(t)
			setup.UseUserState()
			j := setup.Journal{Path: filepath.Join(t.TempDir(), "plan.json")}
			plan, err := j.Catalog().Plan([]setup.AppID{engine})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := j.SavePlan(context.Background(), plan); err != nil {
				t.Fatal(err)
			}
			starter, _ := setup.StarterPictureModel(setup.Journal{}, engine)
			path := setup.PictureModelJournal(j, model)
			mark := func() error { return setup.MarkPictureDefaultWritten(context.Background(), j, model) }
			if model.ID == starter.ID {
				path = setup.StarterModelJournal(j, engine)
				mark = func() error { return setup.MarkStarterDefaultWritten(context.Background(), j, engine) }
			}
			state := setup.ModelState{PlanID: model.ID, Approved: true, Effects: map[string]setup.ModelEffect{}, ProviderConfigured: true}
			for _, a := range model.Assets {
				state.Effects[a.ID] = setup.ModelEffect{Phase: setup.Verified}
			}
			raw, _ := json.Marshal(state)
			if err := os.WriteFile(path, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			if written {
				if err := mark(); err != nil {
					t.Fatal(err)
				}
			}
			controller := &setupModelControllerFake{status: setup.ModelStatus{Plan: starter, Approved: true, Ready: true, ProviderConfigured: true}, disk: setup.ModelDiskStatus{Enough: true}}
			panel := &servicePanel{setupJournal: &j, modelController: controller,
				setupFeatureCheck: func() (setup.FeatureStatus, error) { return setup.FeatureStatus{Installed: true, Available: true}, nil }}
			if engine != setup.PyTorch {
				panel.engineControllers = map[setup.AppID]setupModelController{engine: controller}
			}
			req := httptest.NewRequest("GET", "/setup/model?engine="+string(engine), nil)
			req.Host = "127.0.0.1"
			req.Header.Set("X-Panel-Key", "setup-test-key")
			got := httptest.NewRecorder()
			panel.handler("setup-test-key").ServeHTTP(got, req)
			var reply setupModelReply
			_ = json.Unmarshal(got.Body.Bytes(), &reply)
			var choices []string
			for _, c := range reply.Choices {
				choices = append(choices, c.ID)
			}
			fmt.Fprintf(&b, "%s prepared=%s written=%v: %d plan=%s enabled=%v default-pending=%v choices=%q reason=%q\n", engine, model.ID, written,
				got.Code, reply.Plan.ID, reply.Enabled, reply.DefaultPending, choices, reply.Reason)
		}
	}
	return b.String()
}
