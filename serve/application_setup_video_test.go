package main

import (
	"context"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	modelwire "github.com/openabstractions/abstraction-model/go/abstraction/model/api"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	router "github.com/openabstractions/abstraction-router/go"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// setupManifestDirectory is an applications@3 OpenCode whose kept,
// signature-covered manifest declares one ModelNeed of modality.
func setupManifestDirectory(modality string) *applicationDirectory {
	d := setupDirectory(setupGrants())
	d.unconfirmed = map[string]selfMark{}
	m := registration.Manifest{Version: "applications@3", Name: "opencode", Title: "OpenCode",
		Offers: appmodel.CommandDeclaration{Version: "appmodel@1"}, Host: registration.HostRecipe{ReadinessDeadlineMs: 100},
		Needs: registration.Needs{Models: []registration.ModelNeed{{Modality: modality, RequiredFeatures: []string{}, Placement: registration.PlacementAny}}}}
	raw := registration.EncodeManifest(&m)
	d.v3 = &applicationV3Registrations{entries: map[string]applicationV3Registration{"opencode": {State: "enabled"}},
		files: map[string]applicationV3ManifestFile{"opencode": {Raw: raw, Digest: applicationV3Hash(raw),
			Source: applicationV3Source{Program: setupTestApp, FileKey: "fixture-held-key", Code: identity.Code{Trusted: true}, Proof: identity.ProofBound}}}}
	return d
}

// RequestSetup for video: the caller's kept manifest must declare a video
// ModelNeed before rights are decided; a pool below LTX-2.5's need answers
// cannot_run with one sentence; a served set answers already_set_up;
// otherwise the person is asked.
func TestRequestSetupVideo(t *testing.T) {
	ctx := context.Background()
	subject := rights.Subject{Account: setupTestAccount, Program: setupTestApp}

	d := setupManifestDirectory("image")
	calls := 0
	d.decide = func(context.Context, rights.Subject, string, string) (bool, error) { calls++; return true, nil }
	q := &setupRequests{lastRead: time.Now()}
	if got := q.request(ctx, d, subject, "video"); got.Outcome != applications.SetupOutcomeForbidden || got.Reason != "manifest:use:video" || calls != 0 || q.pending != nil {
		t.Fatal("undeclared video", got, calls)
	}

	pool := int64(32 << 30)
	fit := func(context.Context, modelwire.CatalogUse) modelwire.FitResult {
		return modelwire.FitResult{Outcome: modelwire.FitOutcomeFitted, PoolBytes: pool}
	}
	served, selected := false, false
	ltx, ok := product.FirstOfferOf(router.ProfileVideo)
	if !ok || ltx.Model != "ltx-2.5" {
		t.Fatalf("the video package's first video offer is %q", ltx.Model)
	}
	check := videoSetupCheck(ltx, true,
		func(_ context.Context, model string) bool { return served && model == "ltx-2.5" },
		func(_ context.Context, account string) iwire.SelectionReadV2 {
			if !selected || account != setupTestAccount {
				return iwire.SelectionReadV2{Outcome: iwire.SelectionReadOutcomeUnknown}
			}
			return iwire.SelectionReadV2{Outcome: iwire.SelectionReadOutcomeFound, Policy: &iwire.SelectionPolicyV2{
				Name: setupVideoPolicy, Candidates: []iwire.SelectionCandidateV2{{Model: "ltx-2.5", Placement: iwire.CandidatePlacementLocal}},
			}}
		}, fit)
	d = setupManifestDirectory("video")
	q = &setupRequests{lastRead: time.Now()}
	q.bind(setupChecks(runtimeSetupCheck(fit, nil), check))
	if got := q.request(ctx, d, subject, "video"); got.Outcome != applications.SetupOutcomeCannotRun ||
		got.Reason != "This PC has 32 GB free for models; LTX-2.5 needs 53 GB." || q.pending != nil {
		t.Fatal("small pool", got)
	}
	served = true
	if result, reason, ok := check(ctx, subject, "video"); ok {
		t.Fatal("a ready but unselected video stops for the chooser, even when Fit's pool is low", result, reason)
	}
	pool, selected = 96<<30, true
	if got := q.request(ctx, d, subject, "video"); got.Outcome != applications.SetupOutcomeAlreadySetUp || got.Reason != "LTX-2.5 makes video with sound on this PC." || q.pending != nil {
		t.Fatal("served", got)
	}
	served = false
	if got := q.request(ctx, d, subject, "video"); got.Outcome != applications.SetupOutcomeAsked || q.pending == nil || q.pending.Use != "video" || q.pending.Application != "OpenCode" {
		t.Fatal("asked", got, q.pending)
	}
	if outcome, reason, ok := videoSetupCheck(ltx, false, nil, nil, fit)(ctx, subject, "video"); !ok || outcome != applications.SetupOutcomeCannotRun || reason != "LTX-2.5 has no reviewed engine for this PC yet." {
		t.Fatal("no engine", outcome, reason, ok)
	}
}

// The runtime admits a video question only for a video offer stated by its
// own title, use policy, memory need and download size.
func TestSetupVideoFactCheck(t *testing.T) {
	const peak = 53 << 30
	size := product.OfferSize(sdcppOffer(t, "ltx-2.5"))
	fact := asks.SetupVideoFact{Model: "ltx-2.5", Title: "LTX-2.5", License: "LTX-2 Community License Agreement",
		Sources:       []asks.SetupVideoSource{{Repository: "Lightricks/LTX-2.5", Revision: "5e6e71018ee1756ed329b697a7b4aedc934dfce9"}},
		DownloadBytes: size, PeakBytes: size + 1, MemoryBytes: peak, Presets: []asks.SetupVideoPreset{}}
	if err := setupVideoFactCheck(fact); err != nil {
		t.Fatal(err)
	}
	if _, err := asks.SetupFactSlots(asks.SetupQuestionFacts{Requester: "OpenCode", RequestUse: "video", Video: &fact}); err != nil {
		t.Fatal(err)
	}
	ready := fact
	ready.DownloadBytes, ready.PeakBytes = 0, 0
	if err := setupVideoFactCheck(ready); err != nil {
		t.Fatal("already prepared set", err)
	}
	for name, change := range map[string]func(*asks.SetupVideoFact){
		"model":   func(f *asks.SetupVideoFact) { f.Model = "ltx-9" },
		"title":   func(f *asks.SetupVideoFact) { f.Title = "Another" },
		"license": func(f *asks.SetupVideoFact) { f.License = "MIT" },
		"memory":  func(f *asks.SetupVideoFact) { f.MemoryBytes = 1 },
		"size":    func(f *asks.SetupVideoFact) { f.DownloadBytes = 1 },
	} {
		changed := fact
		change(&changed)
		if setupVideoFactCheck(changed) == nil {
			t.Fatal(name, "admitted")
		}
	}
}
