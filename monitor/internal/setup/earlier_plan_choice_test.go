package setup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// writeHalfDonePlan stores plan as an approved, unfinished Setup journal, the
// way the version that made it left it.
func writeHalfDonePlan(t *testing.T, plan Plan) Journal {
	t.Helper()
	raw, err := json.Marshal(State{Plan: plan, ApprovedPlanID: plan.ID, Effects: map[string]Effect{}, Configuration: map[string]bool{}})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "setup", "plan.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return Journal{Path: path}
}

func rekeyPlan(plan Plan) Plan {
	key, _ := json.Marshal(struct {
		Catalog  string  `json:"catalog"`
		Selected []AppID `json:"selected"`
	}{plan.CatalogSHA256, plan.Selected})
	sum := sha256.Sum256(key)
	plan.ID = hex.EncodeToString(sum[:])
	return plan
}

// A Setup another version left half done opens as review-only history even
// when it chose apps this version no longer offers in Setup. A plan of this
// version naming an unknown choice stays refused.
func TestHalfDoneSetupOfAnotherVersionOpensWithoutItsLeftChoices(t *testing.T) {
	ctx := context.Background()
	for _, file := range []string{"plan-0.9.0.json", "plan-0.9.1-preview4.json"} {
		raw, err := os.ReadFile(filepath.Join("testdata", file))
		if err != nil {
			t.Fatal(err)
		}
		var plan Plan
		if err := json.Unmarshal(raw, &plan); err != nil {
			t.Fatal(err)
		}
		status, err := NewRunner(writeHalfDonePlan(t, plan), &fakeTransfer{}).Status(ctx)
		if err != nil || status.Plan.ID != plan.ID || status.Plan.Preparable {
			t.Fatalf("%s: Setup did not open the earlier plan as history: %+v, %v", file, status.Plan, err)
		}
	}

	current := NewCatalog()
	invented := mustPlan(t, current, SelectionEngine)
	invented.Selected = []AppID{"invented-app", SelectionEngine}
	invented.CatalogSHA256 = hex.EncodeToString(make([]byte, 32))
	invented = rekeyPlan(invented)
	if _, err := NewRunner(writeHalfDonePlan(t, invented), &fakeTransfer{}).Status(ctx); err != nil {
		t.Fatalf("an invented choice of another version: %v", err)
	}

	own := mustPlan(t, current, SelectionEngine)
	own.Selected = []AppID{"invented-app", SelectionEngine}
	own = rekeyPlan(own)
	if err := writeHalfDonePlan(t, own).recognizePriorIdentity(own); err == nil {
		t.Fatal("a plan of this version with an unknown choice was accepted")
	}
}

// Records 0.9.0 and preview .4 wrote keep their stored names byte for byte:
// the retired app component "comfyui-app" and the retained build record
// "oa_build_comfy" read, and a new plan carries the record on unchanged.
func TestEarlierRecordsKeepTheirStoredNames(t *testing.T) {
	ctx := context.Background()
	retained := `{"component":"comfyui-app","version":"0.8.1","root":"C:\\Users\\person\\AppData\\Local\\OpenAbstractions\\apps\\comfyui-app"}`
	for _, file := range []string{"plan-0.9.0.json", "plan-0.9.1-preview4.json"} {
		plan, err := os.ReadFile(filepath.Join("testdata", file))
		if err != nil {
			t.Fatal(err)
		}
		raw := `{"plan":` + string(plan) + `,"approved_plan_id":"","effects":{"comfyui-app":{"phase":"pending"}},"configuration":{},"oa_build_comfy":` + retained + `}`
		path := filepath.Join(t.TempDir(), "setup", "plan.json")
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		j := Journal{Path: path}
		state, err := j.Load(ctx)
		if err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		if _, ok := state.Effects["comfyui-app"]; !ok || state.RetainedArchive == nil || string(*state.RetainedArchive) != retained {
			t.Fatalf("%s: the earlier records did not read: %+v", file, state)
		}
		if _, err := j.SavePlan(ctx, mustPlan(t, NewCatalog(), SelectionEngine)); err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		written, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var saved map[string]json.RawMessage
		if err := json.Unmarshal(written, &saved); err != nil {
			t.Fatal(err)
		}
		if string(saved["oa_build_comfy"]) != retained {
			t.Fatalf("%s: oa_build_comfy changed: %s", file, saved["oa_build_comfy"])
		}
	}
}
