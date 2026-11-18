package setup

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// These receipts came from independently built and run old Setup source.
// The product journals are wholly Pending. The separately archived small
// Verified plans are inputs for the Configure test, never for product plans.
func TestReadHistoricalPendingPictureJournals(t *testing.T) {
	const evidenceEnv = "OA_TEST30_RECEIVER_INPUT_DIR"
	root := os.Getenv(evidenceEnv)
	if root == "" {
		t.Skipf("set %s to the original retained Part A evidence directory", evidenceEnv)
	}
	if !filepath.IsAbs(root) {
		t.Fatalf("%s must be an absolute path", evidenceEnv)
	}

	versions := []struct {
		version       string
		capture       string
		source        string
		buildSHA256   string
		receiptSHA256 string
	}{
		{
			version:       "0.8.0",
			capture:       "080/captures/test30-0.8.0-2421484861",
			source:        "bf142588e9e76feb053558a0c20640f5f9ca30b3",
			buildSHA256:   "3c27ab8f74df4fb29f91cf6aa4f436af0ebdf79eda456801b7d283e13487cc74",
			receiptSHA256: "9df0e63ded4a5e07ff8ea0f76feda6ea99ba231e04afecb69d83809479a741c6",
		},
		{
			version:       "0.8.1",
			capture:       "081/captures/test30-0.8.1-499275587",
			source:        "fecc3256e40a1a885e38cafecc564ca216c3eda3",
			buildSHA256:   "64c0b59526595d5e09437f25f06fdc0561aa2436e5acdd4fbf13e2235e2d9951",
			receiptSHA256: "b45f0745a4fb97705c7631b29da838fc18ff746a36836879deb0cf1e6d33dc75",
		},
	}
	plans := []struct {
		key     string
		journal string
		planID  string
		model   string
	}{
		{"compact-klein", "setup/model-pytorch-compact.json", "fb55c30b3a2033b9d15f2c3b892110684189c0381cd33110532dc585736ef707", "flux2-klein-4b-compact"},
		{"full-klein", "setup/model-pytorch.json", "efce852a5085946e4eb4d4f61e520b81e5dbb3bef8c5d3d042f39bb89e572553", "flux2-klein-4b"},
	}

	for _, old := range versions {
		t.Run(old.version, func(t *testing.T) {
			capture := filepath.Join(root, filepath.FromSlash(old.capture))
			var receipt struct {
				Kind        string `json:"kind"`
				Version     string `json:"version"`
				Source      string `json:"source"`
				BuildSHA256 string `json:"build_sha256"`
				Records     map[string]struct {
					PlanID     string `json:"plan_id"`
					Journal    string `json:"journal"`
					SHA256     string `json:"sha256"`
					AssetPhase Phase  `json:"asset_phase"`
				} `json:"records"`
			}
			raw := readPinnedHistoricalJournal(t, filepath.Join(capture, "part-a-receipt.json"), old.receiptSHA256)
			if err := json.Unmarshal(raw, &receipt); err != nil {
				t.Fatal(err)
			}
			if receipt.Kind != "source-built-test30-part-a" || receipt.Version != old.version || receipt.Source != old.source || receipt.BuildSHA256 != old.buildSHA256 {
				t.Fatalf("unexpected receipt provenance: %q %q %q %q", receipt.Kind, receipt.Version, receipt.Source, receipt.BuildSHA256)
			}
			for _, expected := range plans {
				t.Run(expected.key, func(t *testing.T) {
					setupJournal := Journal{Path: filepath.Join(capture, "setup", "plan.json")}
					plan, _ := PictureOfferPlan(setupJournal, PyTorch, expected.model)
					if plan.ID != expected.planID {
						t.Fatalf("current plan ID = %s, want %s", plan.ID, expected.planID)
					}
					pin, ok := receipt.Records[expected.key]
					if !ok || pin.PlanID != expected.planID || pin.Journal != expected.journal || pin.AssetPhase != Pending {
						t.Fatalf("unexpected journal pin: %+v", pin)
					}
					journalPath := filepath.Join(capture, filepath.FromSlash(expected.journal))
					if got := PictureModelJournal(setupJournal, plan); got != journalPath {
						t.Fatalf("receiving journal path = %q, want %q", got, journalPath)
					}

					readPinnedHistoricalJournal(t, journalPath, pin.SHA256)
					controller := ModelController{Plan: &plan, JournalPath: journalPath}
					state, err := controller.load(t.Context())
					readPinnedHistoricalJournal(t, journalPath, pin.SHA256)
					if err != nil {
						t.Fatal(err)
					}
					if state.PlanID != expected.planID || !state.Approved || state.ProviderConfigured || state.ProviderConfiguring || state.ProviderFailure != "" || state.DefaultWritten {
						t.Fatalf("unexpected approval or Configure state: %+v", state)
					}
					if len(state.Effects) != len(plan.Assets) {
						t.Fatalf("journal effect count = %d, want %d", len(state.Effects), len(plan.Assets))
					}
					for _, asset := range plan.Assets {
						if effect := state.Effects[asset.ID]; effect != (ModelEffect{Phase: Pending}) {
							t.Errorf("asset %q effect = %+v, want Pending with no work or staged file", asset.ID, effect)
						}
					}
					t.Logf("read %d approved Pending assets for %s (%s), journal %s", len(plan.Assets), old.version, old.source, pin.SHA256)
				})
			}
		})
	}
}

func readPinnedHistoricalJournal(t *testing.T, path, wantSHA256 string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	if got := hex.EncodeToString(sum[:]); got != wantSHA256 {
		t.Fatalf("SHA-256 of %s = %s, want %s", path, got, wantSHA256)
	}
	return raw
}
