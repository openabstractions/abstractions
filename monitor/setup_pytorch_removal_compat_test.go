package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

type preview2EngineRemovalReceipt struct {
	Source  string
	Markers map[string]struct{ SHA256, ComponentRoot string }
}

func readPreview2EngineRemovalReceipt(t *testing.T) (string, preview2EngineRemovalReceipt) {
	root := os.Getenv("OA_TEST73_PREVIEW2_MARKER_INPUT_DIR")
	if root == "" {
		t.Skip("the current receiver needs the original isolated .2 journal fixtures")
	}
	if !filepath.IsAbs(root) {
		t.Fatal("the .2 fixture directory must be absolute")
	}
	rawReceipt, err := os.ReadFile(filepath.Join(root, "receipt.json"))
	if err != nil {
		t.Fatal(err)
	}
	var receipt preview2EngineRemovalReceipt
	if err := json.Unmarshal(rawReceipt, &receipt); err != nil {
		t.Fatal(err)
	}
	if receipt.Source != "405b956601036bb223f92450db83ef1067fa7898" || len(receipt.Markers) != 6 {
		t.Fatal("the .2 fixture receipt has unexpected provenance or cases")
	}
	return root, receipt
}

func TestSetupSettlesPreview2PyTorchRemovalWithoutEffects(t *testing.T) {
	root, receipt := readPreview2EngineRemovalReceipt(t)
	for _, phase := range []setup.Phase{setup.Staged, setup.Checked} {
		for _, files := range []string{"present", "missing"} {
			name := string(phase) + "-" + files
			t.Run(name, func(t *testing.T) {
				dir := filepath.Join(root, name)
				origin := filepath.Join(dir, "plan.json")
				raw, err := os.ReadFile(origin)
				if err != nil {
					t.Fatal(err)
				}
				digest := sha256.Sum256(raw)
				marker := receipt.Markers[name]
				if hex.EncodeToString(digest[:]) != marker.SHA256 || !filepath.IsLocal(marker.ComponentRoot) {
					t.Fatal("the .2 journal or its component root differs from the original receipt")
				}
				if err := setup.UseRuntimeState(dir); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(setup.UseUserState)
				j := setup.Journal{Path: filepath.Join(t.TempDir(), "plan.json")}
				if err := os.WriteFile(j.Path, raw, 0o600); err != nil {
					t.Fatal(err)
				}
				engineRoot := filepath.Join(dir, marker.ComponentRoot)
				checkPreview2PyTorchFixtureFiles(t, engineRoot, files == "present")
				assertSetupSettlesPreview2Marker(t, j, phase)
				checkPreview2PyTorchFixtureFiles(t, engineRoot, files == "present")
				original, err := os.ReadFile(origin)
				if err != nil || !bytes.Equal(original, raw) {
					t.Fatalf("the receiving Panel changed the original .2 journal: %v", err)
				}
			})
		}
	}
}

func assertSetupSettlesPreview2Marker(t *testing.T, j setup.Journal, phase setup.Phase) {
	t.Helper()
	ctx := t.Context()
	const component = "pytorch-engine"
	before, err := j.Load(ctx)
	if err != nil {
		t.Fatal(err)
	}
	effect := before.Effects[component]
	if !effect.Removing || effect.Phase != phase || effect.ComponentRootKey == "" ||
		before.Plan.ID == "" || before.ApprovedPlanID != before.Plan.ID {
		t.Fatalf("the .2 fixture lacks its approved and interrupted phase: %+v", effect)
	}

	p := &servicePanel{setupJournal: &j}
	handler := p.handler("setup-test-key")
	body, err := json.Marshal(setupChoiceRequest{ComponentID: component, PlanID: before.Plan.ID})
	if err != nil {
		t.Fatal(err)
	}
	denied := panelPost(t, handler, "/setup/settle-removal", "{\"component_id\":\"pytorch-engine\",\"plan_id\":\"another-plan\"}")
	if denied.Code != http.StatusConflict {
		t.Fatalf("settling with a different plan returned %d and %q", denied.Code, denied.Body.String())
	}
	unchanged, err := j.Load(ctx)
	if err != nil || !reflect.DeepEqual(before, unchanged) {
		t.Fatalf("a different plan changed the marker: %v", err)
	}

	out := panelPost(t, handler, "/setup/settle-removal", string(body))
	if out.Code != http.StatusOK {
		t.Fatalf("settle returned %d and %q", out.Code, out.Body.String())
	}
	var response setupPanelStatus
	if err := json.Unmarshal(out.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Ready || response.StepID != "" || len(response.Actions) != 0 || len(response.Outcomes) != 0 {
		t.Fatalf("settle published readiness or scheduled work: %+v", response.Status)
	}
	effect.Removing = false
	effect.Revision++
	effect.Reason = "The interrupted removal was stopped; the package stays as it was"
	before.Effects[component] = effect
	settled, err := j.Load(ctx)
	if err != nil || !reflect.DeepEqual(settled, before) {
		t.Fatalf("settle changed more than interruption bookkeeping: %+v, %v", settled.Effects[component], err)
	}
	for _, row := range response.Components {
		if row.ID == component {
			if !reflect.DeepEqual(row.Effect, effect) {
				t.Fatalf("settle changed the reported phase or outcome: %+v", row.Effect)
			}
			return
		}
	}
	t.Fatal("the settled engine disappeared from the response")
}

func checkPreview2PyTorchFixtureFiles(t *testing.T, root string, present bool) {
	t.Helper()
	entries, err := os.ReadDir(root)
	if err != nil || !present && len(entries) != 0 || present && len(entries) != 2 {
		t.Fatalf("the .2 component changed: %d entries, %v", len(entries), err)
	}
	for path, contents := range map[string]string{
		filepath.Join(root, "engine", "person.txt"): "disposable engine file",
		filepath.Join(root, "sandbox.json"):         "inert sandbox marker",
	} {
		if !present {
			if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("a missing fixture file appeared: %v", err)
			}
			continue
		}
		raw, err := os.ReadFile(path)
		if err != nil || string(raw) != contents {
			t.Fatalf("a fixture file changed: %q, %v", raw, err)
		}
	}
}

func TestSetupKeepsPreview2TheNoiseInterruptedRemoval(t *testing.T) {
	root, receipt := readPreview2EngineRemovalReceipt(t)
	for _, files := range []string{"present", "missing"} {
		t.Run(files, func(t *testing.T) {
			name := "thenoise-" + files
			dir := filepath.Join(root, name)
			marker := receipt.Markers[name]
			origin := filepath.Join(dir, "plan.json")
			raw, err := os.ReadFile(origin)
			digest := sha256.Sum256(raw)
			if err != nil || hex.EncodeToString(digest[:]) != marker.SHA256 || !filepath.IsLocal(marker.ComponentRoot) {
				t.Fatalf("the .2 TheNoise journal or root differs from its capture: %v", err)
			}
			engineRoot := filepath.Join(dir, marker.ComponentRoot)
			if err := setup.UseRuntimeState(dir); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(setup.UseUserState)
			j := setup.Journal{Path: filepath.Join(t.TempDir(), "plan.json")}
			if err := os.WriteFile(j.Path, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			before, err := j.Load(t.Context())
			const component = "thenoise-engine"
			effect := before.Effects[component]
			if err != nil || effect.Phase != setup.Installed || !effect.Removing || before.ApprovedPlanID != before.Plan.ID {
				t.Fatalf("the .2 TheNoise marker is not an approved interrupted removal: %+v, %v", effect, err)
			}
			p := &servicePanel{setupJournal: &j}
			handler := p.handler("setup-test-key")
			settle, err := json.Marshal(setupChoiceRequest{ComponentID: component, PlanID: before.Plan.ID})
			if err != nil {
				t.Fatal(err)
			}
			out := panelPost(t, handler, "/setup/settle-removal", string(settle))
			if out.Code != http.StatusOK || len(p.setupActionsNow()) != 0 || len(p.setupOutcomesNow()) != 0 {
				t.Fatalf("settling the TheNoise marker scheduled work or failed: %d and %q", out.Code, out.Body.String())
			}
			var status setupPanelStatus
			if err := json.Unmarshal(out.Body.Bytes(), &status); err != nil || status.Ready || status.StepID != "" {
				t.Fatalf("settling published readiness or scheduled work: %+v, %v", status, err)
			}
			// The engine is no longer offered: its record settles as any
			// package's, and every other field stays as it was.
			after, err := j.Load(t.Context())
			settled := after.Effects[component]
			if err != nil || settled.Removing || settled.Phase != setup.Installed && settled.Phase != setup.Failed ||
				!strings.HasPrefix(settled.Reason, "The interrupted removal was stopped") {
				t.Fatalf("the earlier engine's removal did not settle: %+v, %v", settled, err)
			}
			effect = settled
			before.Effects[component] = effect
			if !reflect.DeepEqual(after, before) {
				t.Fatalf("settlement changed fields outside the interrupted effect: %+v, %v", after, err)
			}
			original, err := os.ReadFile(origin)
			if err != nil || !bytes.Equal(original, raw) {
				t.Fatalf("the receiver changed the original .2 journal: %v", err)
			}
			if files == "missing" {
				if _, err := os.Lstat(engineRoot); !errors.Is(err, fs.ErrNotExist) {
					t.Fatalf("the missing engine root appeared: %v", err)
				}
			} else {
				data, err := os.ReadFile(filepath.Join(engineRoot, "e", "person.txt"))
				if err != nil || string(data) != "disposable TheNoise file" {
					t.Fatalf("the inert engine file changed: %q, %v", data, err)
				}
			}
		})
	}
}
