package setup

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// release090CodingPlan is the coding plan 0.9.0's Setup recommended and
// recorded in every answer it set up: Qwen3.6 35B.
const release090CodingPlan = "66bd7252ddae9808c545e9458b8edb7f856f37c9db4f7f09c13613059f1df472"

// upgradedWorld is an account 0.9.0's Setup set up with Qwen3.6 35B, its
// journals as that release wrote them, after an upgrade to the release
// whose reviewed coding plan is Qwen4 35B.
func upgradedWorld(t *testing.T) (*stepWorld, ModelPlan) {
	t.Helper()
	earlier, ok := CodingModelPlanByID(release090CodingPlan)
	if !ok || earlier.Title != "Qwen3.6 35B" || earlier.Assets[0].Path != "Qwen3.6-35B-A3B-UD-Q4_K_XL.gguf" {
		t.Fatalf("0.9.0's coding plan is not found: %+v", earlier)
	}
	w := newStepWorld(t)
	w.plan = CodingModelPlan()
	writeStepState(t, w, StepState{Progress: stepReady, Use: UseCode, Title: earlier.Title, Family: "qwen3.6-35b-a3b",
		ModelPlanID: earlier.ID, Hosted: true, Selected: true, At: "2026-12-05T10:00:00Z"})
	raw, err := json.Marshal(ModelState{PlanID: earlier.ID, Approved: true, ProviderConfigured: true,
		Effects: map[string]ModelEffect{"coding": {Phase: Verified, StagedPath: filepath.Join(w.root, "models", "coding", "earlier.gguf")}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(w.codingJournal(), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	w.hostedNow, w.selected, w.lastFamily = true, true, "qwen3.6-35b-a3b"
	w.hosting = StepHosting{Name: "qwen3.6-35b-a3b"}
	return w, earlier
}

func (w *stepWorld) codingJournal() string { return filepath.Join(w.root, "coding-model.json") }

func journalPlan(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return journalPlanID(raw)
}

// With room for Qwen4 35B the person's Set up asks once for its download.
// Qwen3.6 35B stays hosted and the chat default while it downloads; the
// coding-model journal moves to the Qwen4 plan and keeps 0.9.0's record
// beside it. Before, the run stopped with "model journal differs from
// reviewed plan".
func TestStepUpgradeFrom090DownloadsQwen4WhileQwen36Serves(t *testing.T) {
	w, earlier := upgradedWorld(t)
	plan := CodingModelPlan()
	s := w.step()
	s.Owners.Fit = func(context.Context, string) (StepFit, error) {
		return StepFit{Pick: &StepPick{Title: plan.Title, Family: "qwen4-35b-a3b", DownloadBytes: plan.DownloadBytes, NeedBytes: 43_015_570_656,
			License: "Apache-2.0", Digest: "sha256:" + plan.Assets[0].Download.SHA256, CatalogVersion: "2026-12-12.1", Context: 32768}, PoolBytes: 1 << 40}, nil
	}
	signedOut := errors.New("signed out during the download")
	w.waitErr = func(int) error { return signedOut }
	if _, err := s.Run(context.Background()); !errors.Is(err, signedOut) {
		t.Fatalf("run = %v", err)
	}
	if w.asked != 1 || !strings.Contains(w.questions[0].Facts["code"], `"title":"Qwen4 35B"`) {
		t.Fatalf("asked %d: %+v", w.asked, w.questions)
	}
	if w.transfer.reserves != 1 || !w.hostedNow || !w.selected || w.lastFamily != "qwen3.6-35b-a3b" {
		t.Fatalf("reserves %d hosted %v selected %v %q", w.transfer.reserves, w.hostedNow, w.selected, w.lastFamily)
	}
	if got := journalPlan(t, w.codingJournal()); got != plan.ID {
		t.Fatalf("coding journal plan %s", got)
	}
	if got := journalPlan(t, filepath.Join(w.root, "coding-model.plan-"+earlier.ID[:16]+".json")); got != earlier.ID {
		t.Fatalf("0.9.0's record %s", got)
	}
}

// Without room for Qwen4 35B, on the disk or in memory for models, Qwen3.6
// 35B stays the chat default with no question and no download, and the
// journal keeps the sentence Settings shows.
func TestStepUpgradeFrom090KeepsQwen36WithoutRoom(t *testing.T) {
	plan := CodingModelPlan()
	for name, tc := range map[string]struct {
		free   uint64
		served bool
		kept   string
	}{
		"disk":   {20_000_000_000, false, "Qwen4 35B needs 39 GB of free disk space; 20 GB is free."},
		"memory": {1 << 40, true, "Qwen4 35B needs more memory for models than this computer has."},
	} {
		t.Run(name, func(t *testing.T) {
			w, earlier := upgradedWorld(t)
			s := w.step()
			c := w.controller()
			c.FreeBytes = func(string) (uint64, error) { return tc.free, nil }
			s.Owners.Model = c
			s.Owners.Fit = func(context.Context, string) (StepFit, error) {
				if tc.served {
					return StepFit{Pick: &StepPick{Title: earlier.Title, Family: "qwen3.6-35b-a3b", Served: true, License: "Apache-2.0",
						Digest: "sha256:" + earlier.Assets[0].Download.SHA256, Context: 32768}, PoolBytes: 30_000_000_000}, nil
				}
				return StepFit{Pick: &StepPick{Title: plan.Title, Family: "qwen4-35b-a3b", DownloadBytes: plan.DownloadBytes, License: "Apache-2.0",
					Digest: "sha256:" + plan.Assets[0].Download.SHA256, Context: 32768}, PoolBytes: 1 << 40}, nil
			}
			for run := 1; run <= 2; run++ {
				if outcome, err := s.Run(context.Background()); err != nil || outcome != stepAlreadySetUp {
					t.Fatalf("run %d = %q, %v", run, outcome, err)
				}
			}
			if w.asked != 0 || w.transfer.reserves != 0 || !w.selected || w.lastFamily != "qwen3.6-35b-a3b" || w.selects != 0 {
				t.Fatalf("asked %d reserves %d selected %v %q selects %d", w.asked, w.transfer.reserves, w.selected, w.lastFamily, w.selects)
			}
			state, err := s.Load(context.Background())
			if err != nil || !state.Ready() || state.Kept != tc.kept || state.ModelPlanID != earlier.ID {
				t.Fatalf("state %+v, %v", state, err)
			}
			if n := w.last(); n.Title != "Already set up" || n.Body != "Apps use Qwen3.6 35B on this computer." {
				t.Fatalf("notice %+v", n)
			}
			if got := journalPlan(t, w.codingJournal()); got != earlier.ID {
				t.Fatalf("coding journal plan %s", got)
			}
		})
	}
}

// An account the pre-step Setup of 0.9.0 set up holds only the coding-model
// journal at Qwen3.6 35B, and its step journal reads Not now. The person's
// Set up asks once for Qwen4 35B and moves the coding-model journal to it.
func TestStepUpgradeFromEarlierSetupWithNotNowAsksForQwen4(t *testing.T) {
	w, earlier := upgradedWorld(t)
	writeStepState(t, w, StepState{Progress: stepDeclined, Use: UseCode, At: "2026-11-28T08:28:27Z"})
	plan := CodingModelPlan()
	s := w.step()
	s.Owners.Fit = func(context.Context, string) (StepFit, error) {
		return StepFit{Pick: &StepPick{Title: plan.Title, Family: "qwen4-35b-a3b", DownloadBytes: plan.DownloadBytes, NeedBytes: 43_015_570_656,
			License: "Apache-2.0", Digest: "sha256:" + plan.Assets[0].Download.SHA256, CatalogVersion: "2026-12-12.1", Context: 32768}, PoolBytes: 1 << 40}, nil
	}
	finish := w.step()
	finish.Finish = true
	if outcome, err := finish.Run(context.Background()); err != nil || outcome != stepDeferredByFinish || w.asked != 0 {
		t.Fatalf("Finish = %q, %v asked %d", outcome, err, w.asked)
	}
	signedOut := errors.New("signed out during the download")
	w.waitErr = func(int) error { return signedOut }
	if _, err := s.Run(context.Background()); !errors.Is(err, signedOut) {
		t.Fatalf("run = %v", err)
	}
	if w.asked != 1 || !strings.Contains(w.questions[0].Facts["code"], `"title":"Qwen4 35B"`) {
		t.Fatalf("asked %d: %+v", w.asked, w.questions)
	}
	if got := journalPlan(t, w.codingJournal()); got != plan.ID {
		t.Fatalf("coding journal plan %s", got)
	}
	if got := journalPlan(t, filepath.Join(w.root, "coding-model.plan-"+earlier.ID[:16]+".json")); got != earlier.ID {
		t.Fatalf("0.9.0's record %s", got)
	}
}
