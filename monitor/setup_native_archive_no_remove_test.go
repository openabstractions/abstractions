package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// Owner, 2026-12-05 (question 73): native-archive folders get no Remove in
// Setup; their files stay; no legacy rows are kept. The Panel's own routes
// serve no native-archive Remove. An approved plan with installed PyTorch and
// TheNoise and an earlier release's record of ComfyUI's OA build keeps its
// journal and files, and the overview names no earlier-build row or Remove
// action. ComfyUI itself left the core Setup (ruling 2026-11-28 1.2).
func TestSetupOffersNoRemoveForNativeArchives(t *testing.T) {
	stubOverviewMachine(t)
	dir := t.TempDir()
	journal := setup.Journal{Path: filepath.Join(dir, "plan.json")}
	plan, err := journal.Catalog().Plan([]setup.AppID{setup.PyTorch, setup.TheNoise})
	if err != nil {
		t.Fatal(err)
	}
	state, err := journal.SavePlan(t.Context(), plan)
	if err != nil {
		t.Fatal(err)
	}
	for _, component := range []string{"pytorch-engine", "thenoise-engine"} {
		state.Effects[component] = setup.Effect{Phase: setup.Installed, Revision: 1}
	}
	raw, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	// The earlier OA build an approved plan keeps, as an earlier release
	// recorded it.
	var record map[string]any
	if err := json.Unmarshal(raw, &record); err != nil {
		t.Fatal(err)
	}
	record["oa_build_comfy"] = map[string]any{"artifact": map[string]any{"version": "0.8.0-r27", "native_resources": map[string]any{}},
		"effect": map[string]any{"phase": "installed", "revision": 1}}
	before, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(journal.Path, before, 0o600); err != nil {
		t.Fatal(err)
	}
	kept := filepath.Join(dir, "person.txt")
	if err := os.WriteFile(kept, []byte("kept"), 0o600); err != nil {
		t.Fatal(err)
	}

	p := &servicePanel{setupJournal: &journal}
	handler := p.handler("setup-test-key")
	for _, request := range []struct{ path, body string }{
		{"/setup/uninstall", `{"component_id":"comfyui-app","plan_id":"` + plan.ID + `","confirm":true}`},
		{"/setup/comfy/remove-oa-build", `{"confirm":true}`},
	} {
		if out := panelPost(t, handler, request.path, request.body); out.Code != http.StatusNotFound {
			t.Errorf("POST %s: %d %q", request.path, out.Code, out.Body.String())
		}
	}
	for _, engine := range []setup.AppID{setup.PyTorch, setup.TheNoise} {
		body, _ := json.Marshal(setupChoiceRequest{Engine: engine, PlanID: plan.ID, Confirm: true})
		if out := panelPost(t, handler, "/setup/engine/remove", string(body)); out.Code == http.StatusOK {
			t.Errorf("%s was removed: %q", engine, out.Body.String())
		}
	}
	if len(p.setupActionsNow()) != 0 || len(p.setupOutcomesNow()) != 0 {
		t.Fatalf("a Remove request started a step: %+v", p.setupActionsNow())
	}
	after, err := os.ReadFile(journal.Path)
	if err != nil || !bytes.Equal(after, before) {
		t.Fatalf("a Remove request changed the setup journal: %v", err)
	}
	if raw, err := os.ReadFile(kept); err != nil || string(raw) != "kept" {
		t.Fatalf("the person's file did not stay: %q, %v", raw, err)
	}

	got := installHandlerFor(handler)("GET", "/setup/overview", "")
	if got.Code != http.StatusOK {
		t.Fatalf("GET /setup/overview: %d %s", got.Code, got.Body.String())
	}
	var overview struct {
		PictureApplication json.RawMessage `json:"picture_application"`
		Engines            []struct {
			ID        string `json:"id"`
			CanRemove bool   `json:"can_remove"`
		} `json:"engines"`
	}
	if err := json.Unmarshal(got.Body.Bytes(), &overview); err != nil {
		t.Fatal(err)
	}
	// ComfyUI left the core Setup: no row names the earlier build.
	if len(overview.PictureApplication) != 0 || strings.Contains(got.Body.String(), "oa_build") {
		t.Errorf("the overview names an earlier picture build: %s", got.Body.String())
	}
	for _, engine := range overview.Engines {
		if (engine.ID == string(setup.PyTorch) || engine.ID == string(setup.TheNoise)) && engine.CanRemove {
			t.Errorf("%s offers Remove", engine.ID)
		}
	}
}
