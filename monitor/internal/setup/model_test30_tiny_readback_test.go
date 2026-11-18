package setup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	jobapi "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
)

type test30TinyInput struct {
	version, source, capture, buildSHA256, receiptSHA256 string
}

var test30TinyInputs = []test30TinyInput{
	{"0.8.0", "bf142588e9e76feb053558a0c20640f5f9ca30b3", "080/captures/test30-0.8.0-2421484861",
		"3c27ab8f74df4fb29f91cf6aa4f436af0ebdf79eda456801b7d283e13487cc74", "9df0e63ded4a5e07ff8ea0f76feda6ea99ba231e04afecb69d83809479a741c6"},
	{"0.8.1", "fecc3256e40a1a885e38cafecc564ca216c3eda3", "081/captures/test30-0.8.1-499275587",
		"64c0b59526595d5e09437f25f06fdc0561aa2436e5acdd4fbf13e2235e2d9951", "b45f0745a4fb97705c7631b29da838fc18ff746a36836879deb0cf1e6d33dc75"},
}

func test30EvidenceRoot(t *testing.T) string {
	t.Helper()
	const inputEnv = "OA_TEST30_RECEIVER_INPUT_DIR"
	root := os.Getenv(inputEnv)
	if root == "" {
		t.Skipf("set %s to the original retained Part A evidence directory", inputEnv)
	}
	if !filepath.IsAbs(root) {
		t.Fatalf("%s must be an absolute path", inputEnv)
	}
	return root
}

// TestReadHistoricalVerifiedTinyPlans checks the inputs for Part C using the
// original test-only records and Setup's production file verifier.
func TestReadHistoricalVerifiedTinyPlans(t *testing.T) {
	root := test30EvidenceRoot(t)
	for _, input := range test30TinyInputs {
		t.Run(input.version, func(t *testing.T) { readHistoricalTinyPlan(t, root, input) })
	}
}

func readHistoricalTinyPlan(t *testing.T, root string, input test30TinyInput) ModelController {
	t.Helper()
	capture := filepath.Join(root, filepath.FromSlash(input.capture))
	raw := readPinnedHistoricalJournal(t, filepath.Join(capture, "part-a-receipt.json"), input.receiptSHA256)
	var receipt struct {
		Kind        string       `json:"kind"`
		Source      string       `json:"source"`
		Version     string       `json:"version"`
		BuildSHA256 string       `json:"build_sha256"`
		TinyAssets  []ModelAsset `json:"tiny_assets"`
		Records     map[string]struct {
			PlanID     string `json:"plan_id"`
			Journal    string `json:"journal"`
			SHA256     string `json:"sha256"`
			AssetPhase Phase  `json:"asset_phase"`
		} `json:"records"`
	}
	if err := json.Unmarshal(raw, &receipt); err != nil {
		t.Fatal(err)
	}
	if receipt.Kind != "source-built-test30-part-a" || receipt.Source != input.source || receipt.Version != input.version || receipt.BuildSHA256 != input.buildSHA256 {
		t.Fatalf("unexpected Part A receipt provenance: %q %q %q %q", receipt.Kind, receipt.Source, receipt.Version, receipt.BuildSHA256)
	}
	const tinyID = "c05aa7ac6bef8bf0950f16a63c853d58a92874c48a188bd49d2d4083b4b9247c"
	tiny := receipt.Records["tiny"]
	if tiny.Journal != "tiny.json" || tiny.AssetPhase != Verified || tiny.PlanID != tinyID || len(receipt.TinyAssets) != 2 {
		t.Fatalf("unexpected tiny record: %+v", tiny)
	}
	plan := ModelPlan{Name: "Test 30 tiny transfer", Model: "test30-tiny-transfer",
		Engine: PyTorch, Licenses: []string{"Test fixture"}, Assets: receipt.TinyAssets}
	for _, asset := range plan.Assets {
		plan.DownloadBytes += asset.Download.Bytes
	}
	plan.PeakBytes = plan.DownloadBytes
	planJSON, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(planJSON)
	plan.ID = hex.EncodeToString(sum[:])
	if plan.ID != tinyID {
		t.Fatalf("receiving tiny plan ID = %s, want %s", plan.ID, tinyID)
	}
	for name, record := range receipt.Records {
		if name != "tiny" && record.PlanID == plan.ID {
			t.Fatalf("tiny test plan shares product plan ID with %s", name)
		}
	}

	controller := ModelController{Plan: &plan, JournalPath: filepath.Join(capture, "tiny.json"), StageDir: filepath.Join(capture, "tiny-stage")}
	readPinnedHistoricalJournal(t, controller.JournalPath, tiny.SHA256)
	t.Cleanup(func() { readPinnedHistoricalJournal(t, controller.JournalPath, tiny.SHA256) })
	state, err := controller.load(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !state.Approved || state.PlanID != plan.ID || state.ProviderConfigured || state.ProviderConfiguring || state.ProviderFailure != "" || state.DefaultWritten {
		t.Fatalf("unexpected test-only Configure state: %+v", state)
	}
	for _, asset := range plan.Assets {
		effect := state.Effects[asset.ID]
		path := controller.modelStagePath(asset)
		if effect.Phase != Verified || effect.Shared || effect.Reason != "" || !validWorkIdentity(effect.Work) || effect.StagedPath != path {
			t.Fatalf("unexpected verified stage for %s: %+v", asset.ID, effect)
		}
		if err := checkModelStage(t.Context(), path, asset.Download); err != nil {
			t.Fatalf("rehash original staged file %s: %v", asset.ID, err)
		}
	}
	t.Logf("read and rehashed %d Verified test files for %s (%s), build %s, journal %s",
		len(plan.Assets), input.version, input.source, input.buildSHA256, tiny.SHA256)
	return controller
}

// This source-built seam replays the old tiny transfers into fresh current
// Setup records. The setters arrange recovery states for the test process.
// Engine readiness, loading and registry replies are test substitutions.
func TestConfigureHistoricalTinyPlansVisitsPictureStore(t *testing.T) {
	root := test30EvidenceRoot(t)
	for _, input := range test30TinyInputs {
		t.Run(input.version, func(t *testing.T) {
			original := readHistoricalTinyPlan(t, root, input)
			for _, scenario := range []string{"first", "saved", "interrupted", "matching-saved", "changed-saved", "missing-saved"} {
				t.Run(scenario, func(t *testing.T) {
					testConfigureHistoricalTinyPlan(t, original, scenario)
				})
			}
		})
	}
}

func testConfigureHistoricalTinyPlan(t *testing.T, original ModelController, scenario string) {
	t.Helper()
	ctx := t.Context()
	root := shortTheNoiseHome(t)
	home, err := CurrentHome()
	if err != nil {
		t.Fatal(err)
	}
	plan := original.plan()
	transfer := &downloadTransferFake{store: filepath.Join(root, "tiny-job"), bytes: map[string][]byte{},
		keys: map[string]string{}, link: jobapi.LinkOutcomeLinked}
	for _, asset := range plan.Assets {
		transfer.bytes[asset.Download.SHA256] = readPinnedHistoricalJournal(t, original.modelStagePath(asset), asset.Download.SHA256)
	}
	catalog := fixtureCatalog()
	journal := Journal{Path: filepath.Join(home.Config, "plan.json"), catalogOverride: &catalog}
	enginePlan, err := catalog.Plan([]AppID{PyTorch})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := journal.SavePlan(ctx, enginePlan); err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(root, "inventoryd.exe")
	var registryEdits []string
	registry := &pictureStoreDeclareFixture{theNoiseRegistryFake: theNoiseRegistryFake{
		declaredBy: filepath.Join(root, "Abstraction Panel.exe"), readiness: fwire.DeclarationReadinessReady, accepted: []string{"store:oa-picture"},
		declareOutcome: fwire.DeclarationEditOutcomeApplied, events: &registryEdits,
	}}
	previous, previousRead := setupEngineRegistry, pictureStoreRead
	setupEngineRegistry = func(context.Context) (engineRegistry, error) { return registry, nil }
	var storeCalls, inventoryReads, stageCalls, probeCalls int
	pictureStoreRead = func(context.Context) (bool, error) {
		inventoryReads++
		return true, nil
	}
	t.Cleanup(func() { setupEngineRegistry, pictureStoreRead = previous, previousRead })
	assertCurrentStore := func(ctx context.Context) {
		t.Helper()
		saved, err := journal.Load(ctx)
		if err != nil || saved.PictureStore == nil || !saved.PictureStore.Confirmed || inventoryReads != 1 {
			t.Fatalf("provider work began before current store confirmation: %+v, %d reads, %v", saved.PictureStore, inventoryReads, err)
		}
	}
	controller := ModelController{Plan: &plan, JournalPath: filepath.Join(root, "tiny-current.json"),
		StageDir: pyTorchModelStage(home), ProviderRoot: filepath.Join(root, "engine"), Transfer: transfer,
		LocalResults: true, FreeBytes: func(string) (uint64, error) { return 1 << 30, nil },
		StageModel: func(ctx context.Context, _, _ string, _ map[string]string, _ func(int64, int64) error) error {
			stageCalls++
			assertCurrentStore(ctx)
			return nil
		},
		Probe: func(ctx context.Context, _ string) (bool, error) {
			probeCalls++
			assertCurrentStore(ctx)
			return true, nil
		},
	}
	controller.pictureStorePrepare = func(ctx context.Context, state ModelState) error {
		storeCalls++
		if err := checkPyTorchConfigureFiles(ctx, plan, state, controller.StageDir); err != nil {
			return err
		}
		return registerPictureStoreAt(ctx, journal, home, program, nil)
	}
	if _, err := controller.Start(ctx, ModelApproval{PlanID: plan.ID, DownloadBytes: plan.DownloadBytes, PeakBytes: plan.PeakBytes, Licenses: plan.Licenses}); err != nil {
		t.Fatal(err)
	}
	for _, asset := range plan.Assets {
		for range 2 {
			if _, err := controller.Advance(ctx, asset.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	if scenario != "first" {
		if err := controller.setConfiguring(ctx, true); err != nil {
			t.Fatal(err)
		}
		if scenario != "interrupted" {
			if err := controller.setConfigured(ctx); err != nil {
				t.Fatal(err)
			}
		}
	}
	asset := plan.Assets[0]
	path := controller.modelStagePath(asset)
	wanted := pictureStoreDeclaration(program, pictureStoreConfig(home))
	wantDeclares, wantLists := 1, 4
	var noTransfer fakeTransfer
	switch scenario {
	case "matching-saved":
		// The store is already listed, but Setup has no confirmation for it.
		// The saved model must confirm the accepted store without replaying transfer work.
		registry.declaration = &wanted
		controller.Transfer = &noTransfer
		wantDeclares, wantLists = 0, 3
	case "changed-saved":
		raw := readPinnedHistoricalJournal(t, path, asset.Download.SHA256)
		raw[0] ^= 1
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
	case "missing-saved":
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	status, err := controller.Configure(ctx, false, nil)
	if storeCalls != 1 || len(transfer.keys) != len(plan.Assets) || transfer.links != len(plan.Assets) || transfer.copies != 0 {
		t.Fatalf("Configure visited store %d times and changed transfer effects: %+v (%v)", storeCalls, transfer, err)
	}
	if noTransfer.reserve != 0 || noTransfer.submit != 0 || noTransfer.observe != 0 || noTransfer.copy != 0 {
		t.Fatalf("matching-store Configure replayed transfer work: %+v", noTransfer)
	}
	if scenario == "changed-saved" || scenario == "missing-saved" {
		if err == nil || !strings.Contains(err.Error(), asset.Path) || status.Ready || inventoryReads != 0 || registry.listCalls != 0 || registry.declares != 0 || stageCalls != 0 || probeCalls != 0 {
			t.Fatalf("failed rehash reached registration or readiness: %+v (%v)", status, err)
		}
		return
	}
	if err != nil || !status.Ready || !status.ProviderConfigured || status.ProviderConfiguring ||
		registry.declares != wantDeclares || registry.listCalls != wantLists || len(registryEdits) != 0 {
		t.Fatalf("Configure = %+v (%v), declares=%d lists=%d edits=%v, want declares=%d lists=%d and no other edits",
			status, err, registry.declares, registry.listCalls, registryEdits, wantDeclares, wantLists)
	}
	if (stageCalls == 1) != (scenario == "first") || stageCalls > 1 || probeCalls != 1 || inventoryReads != 1 {
		t.Fatalf("unexpected staging/recovery calls: %d/%d", stageCalls, probeCalls)
	}
	saved, err := journal.Load(ctx)
	if err != nil || saved.PictureStore == nil || !saved.PictureStore.Confirmed ||
		!sameEngineDeclaration(saved.PictureStore.Declaration, wanted) {
		t.Fatalf("Configure did not save the exact readback: %+v (%v)", saved.PictureStore, err)
	}
}
