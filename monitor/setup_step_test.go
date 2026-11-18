package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	model "github.com/openabstractions/abstraction-model/go/abstraction/model/api"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// Download hosting can start from the stage name before the inventory
// hashes it. Observation verifies the current file independently.
func TestSetupStepDownloadedObjectsMatchThePinnedFile(t *testing.T) {
	digest := strings.Repeat("a", 64)
	plan := setup.ModelPlan{Assets: []setup.ModelAsset{{Path: "coder.gguf", Download: setup.PinnedDownload{SHA256: digest}}}}
	models := []modelHostChatModel{{ID: "by-digest", Digest: "sha256:" + digest, Name: "renamed.gguf"},
		{ID: "by-name", Name: digest + ".gguf"}, {ID: "other", Digest: "sha256:" + strings.Repeat("b", 64), Name: "other.gguf"}}
	got := stepDownloadedObjects(plan, "oa-chat-1", models)
	want := []setup.StepLocal{{Store: "oa-chat-1", Object: "by-digest"}, {Store: "oa-chat-1", Object: "by-name"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("objects = %+v", got)
	}
	if got := stepDownloadedObjects(setup.ModelPlan{}, "oa-chat-1", models); got != nil {
		t.Fatalf("a plan with no single file matched %+v", got)
	}
}

// Acceptance: the Settings row shows the model, sign-in start and the chat
// default, with no empty field, in every state the step can leave.
func TestSetupStepSettingsRowHasNoEmptyField(t *testing.T) {
	ready := setup.StepState{Progress: "ready", Title: "Qwen3.6 35B", Family: "qwen3.6-35b-a3b"}
	on := &applications.SignInStart{Wanted: true, Runtime: true, Presenter: true}
	cases := []struct {
		name      string
		state     setup.StepState
		signIn    *applications.SignInStart
		signInErr error
		selected  bool
		chatErr   error
		want      stepView
	}{
		{"set up", ready, on, nil, true, nil, stepView{Model: "Qwen3.6 35B on this PC", SignIn: "Starts at sign-in", ChatDefault: "Chat default for apps", Action: "Check", Ready: true}},
		{"new", setup.StepState{}, &applications.SignInStart{}, nil, false, nil, stepView{Model: "Not set up yet", SignIn: "Starts when an app is set up", ChatDefault: "Apps choose their own model", Action: "Set up"}},
		{"declined with own model", setup.StepState{Progress: "declined"}, on, nil, true, nil, stepView{Model: "Apps use the chat model you chose", SignIn: "Starts at sign-in", ChatDefault: "Chat default for apps", Action: "Set up"}},
		{"declined", setup.StepState{Progress: "declined"}, nil, errors.New("down"), false, errors.New("down"), stepView{Model: "Not set up; you chose Not now", SignIn: "Sign-in start cannot be read now", ChatDefault: "The chat default cannot be read now", Action: "Set up"}},
		{"in progress", setup.StepState{Progress: "approved", Title: "Qwen3.6 35B"}, &applications.SignInStart{Wanted: true}, nil, false, nil, stepView{Model: "Qwen3.6 35B: setting up", SignIn: "Starting at sign-in is being turned on", ChatDefault: "Apps choose their own model", Action: "Show progress"}},
		{"default changed", ready, on, nil, false, nil, stepView{Model: "Qwen3.6 35B on this PC", SignIn: "Starts at sign-in", ChatDefault: "Not the chat default for apps", Action: "Make default", Ready: true}},
		// An earlier release's model kept as the default says why.
		{"kept", setup.StepState{Progress: "ready", Title: "Qwen3.6 35B", Family: "qwen3.6-35b-a3b", Kept: "Qwen4 35B needs more memory for models than this PC has."}, on, nil, true, nil, stepView{Model: "Qwen3.6 35B on this PC. Qwen4 35B needs more memory for models than this PC has.", SignIn: "Starts at sign-in", ChatDefault: "Chat default for apps", Action: "Check", Ready: true}},
		{"served here", setup.StepState{Progress: "ready", Title: "Qwen3.6 35B", Served: true}, on, nil, false, nil, stepView{Model: "Qwen3.6 35B on this PC", SignIn: "Starts at sign-in", ChatDefault: "Not the chat default for apps", Action: "Make default", Ready: true}},
	}
	for _, c := range cases {
		got := stepViewOf(c.state, c.signIn, c.signInErr, c.selected, c.chatErr)
		c.want.Label = "Coding model and pictures for apps"
		if got != c.want {
			t.Errorf("%s: view = %+v, want %+v", c.name, got, c.want)
		}
		if got.Label == "" || got.Model == "" || got.SignIn == "" || got.ChatDefault == "" || got.Action == "" {
			t.Errorf("%s: empty field in %+v", c.name, got)
		}
	}
	if !strings.Contains(settingsPage, `id="setup-step-caption">Checking…<`) || !strings.Contains(settingsPage, "setupStepLoad();") ||
		!strings.Contains(settingsPage, `id="setup-step-label">Coding model and pictures for apps<`) {
		t.Fatal("the Settings page has no setup row that shows state on arrival")
	}
}

// The background presenter starts the step again only for approved,
// unfinished work.
func TestSetupStepResumesAtSignInOnlyWhenPending(t *testing.T) {
	ctx := context.Background()
	if err := setup.UseRuntimeState(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(setup.UseUserState)
	journal, err := setup.DefaultStepJournal()
	if err != nil {
		t.Fatal(err)
	}
	launches := 0
	launch := func() error { launches++; return nil }
	if err := resumeSetupStep(ctx, launch); err != nil || launches != 0 {
		t.Fatalf("new account launched %d, %v", launches, err)
	}
	for _, phase := range []string{"declined", "ready", "approved"} {
		writeStepPhase(t, journal, phase)
		if err := resumeSetupStep(ctx, launch); err != nil {
			t.Fatal(err)
		}
	}
	if launches != 1 {
		t.Fatalf("launched %d times; only approved work resumes", launches)
	}
}

func writeStepPhase(t *testing.T, journal string, phase string) {
	t.Helper()
	s := setup.SetupStep{JournalPath: journal, Owners: setup.StepOwners{
		Fit: func(context.Context, string) (setup.StepFit, error) {
			return setup.StepFit{Pick: &setup.StepPick{Title: "Qwen3.6 35B", Family: "f", Served: true}}, nil
		},
		Ask:                func(context.Context, setup.StepQuestion) (bool, error) { return phase != "declined", nil },
		ApprovalOccurrence: func() string { return "fixture-answer" },
		Model:              setup.ModelController{Plan: &setup.ModelPlan{ID: "x"}},
		Selected: func(context.Context, string) (bool, error) {
			if phase == "approved" {
				return false, errors.New("stop before ready")
			}
			return true, nil
		},
		Select: func(context.Context, string) error { return nil },
	}}
	if err := removeStepJournal(journal); err != nil {
		t.Fatal(err)
	}
	_, _ = s.Run(context.Background())
	state, err := s.Load(context.Background())
	if err != nil || state.Progress != phase {
		t.Fatalf("journal phase %q, want %q: %v", state.Progress, phase, err)
	}
}

func removeStepJournal(path string) error {
	matches, err := filepath.Glob(path + "*")
	if err != nil {
		return err
	}
	for _, m := range matches {
		if err := os.Remove(m); err != nil {
			return err
		}
	}
	return nil
}

func TestSetupStepPicksFromFit(t *testing.T) {
	result := model.FitResult{Outcome: model.FitOutcomeFitted, CatalogVersion: "v", PoolBytes: 10, Entries: []model.FitEntry{
		{Title: "Big", Family: "big", Fit: model.FitNo, Availability: model.AvailabilityDownload, NeedBytes: 40},
		{Title: "Served", Family: "served", Fit: model.FitNo, Availability: model.AvailabilityServed, Machine: "desktop", NeedBytes: 30},
		{Title: "Small", Family: "small", Fit: model.FitFits, Availability: model.AvailabilityDownload, NeedBytes: 5, DownloadBytes: 4, Digest: "sha256:x"},
	}, Pick: fitIndex(2), Smallest: fitIndex(2)}
	fit, err := stepFitOf(result)
	// Slice 1: an entry a paired machine serves is no pick; the first entry
	// this PC fits is.
	if err != nil || fit.Pick == nil || fit.Pick.Title != "Small" || fit.Pick.Served || fit.Pick.Machine != "" || fit.SmallestTitle != "Small" || fit.SmallestNeed != 5 {
		t.Fatalf("fit = %+v %+v, %v", fit, fit.Pick, err)
	}
	result.Entries, result.Pick, result.Smallest = result.Entries[:1], nil, fitIndex(0)
	fit, err = stepFitOf(result)
	if err != nil || fit.Pick != nil || fit.SmallestTitle != "Big" || fit.PoolBytes != 10 {
		t.Fatalf("nothing fits = %+v, %v", fit, err)
	}
	if _, err := stepFitOf(model.FitResult{Outcome: model.FitOutcomeForbidden}); err == nil {
		t.Fatal("a refused Fit was read as an answer")
	}
}

// The paired-case text: Fit answering only a model a paired machine serves
// gives no pick, so the step never writes it as a local chat candidate.
func TestSetupStepPairedOnlyFitIsNoPick(t *testing.T) {
	fit, err := stepFitOf(model.FitResult{Outcome: model.FitOutcomeFitted, PoolBytes: 4, Entries: []model.FitEntry{
		{Title: "Qwen3.6 35B", Family: "qwen3.6-35b-a3b", Fit: model.FitFits, Availability: model.AvailabilityServed, Machine: "desktop", NeedBytes: 25},
	}})
	if err != nil || fit.Pick != nil || fit.SmallestTitle != "" || fit.SmallestNeed != 0 {
		t.Fatalf("paired-only fit = %+v %+v, %v", fit, fit.Pick, err)
	}
}

// Blocking 5: the background presenter starts once, before the first
// notice, however many notices follow; it writes no sign-in entry.
func TestSetupStepStartsThePresenterOnceBeforeItsFirstNotice(t *testing.T) {
	var events []string
	notify := presenterFirst(func() error { events = append(events, "presenter"); return nil },
		func(_ context.Context, n setup.StepNotice) error { events = append(events, n.Title); return nil })
	for _, title := range []string{"Setting up OpenCode", "OpenCode is ready"} {
		if err := notify(context.Background(), setup.StepNotice{Title: title}); err != nil {
			t.Fatal(err)
		}
	}
	if want := []string{"presenter", "Setting up OpenCode", "OpenCode is ready"}; !reflect.DeepEqual(events, want) {
		t.Fatalf("events = %v", events)
	}
	failing := presenterFirst(func() error { return errors.New("no presenter") },
		func(context.Context, setup.StepNotice) error { return nil })
	if err := failing(context.Background(), setup.StepNotice{Title: "x"}); err != nil {
		t.Fatalf("a presenter that cannot start blocked the notice: %v", err)
	}
}

func TestSetupStepClickSentencePerState(t *testing.T) {
	ready := setup.StepState{Progress: "ready", Title: "Qwen3.6 35B", Family: "f"}
	on := &applications.SignInStart{Wanted: true, Runtime: true, Presenter: true}
	cases := []struct {
		name string
		view stepView
		open bool
		want string
	}{
		{"new", stepViewOf(setup.StepState{}, on, nil, false, nil), false, "Answer the question in the window that opened."},
		{"running", stepViewOf(setup.StepState{Progress: "approved", Title: "Qwen3.6 35B"}, on, nil, false, nil), false, "Continuing…"},
		{"selected", stepViewOf(ready, on, nil, true, nil), false, "Checking…"},
		{"not the default", stepViewOf(ready, on, nil, false, nil), false, "Making it the chat default…"},
		// The default cannot be read: the row shows Check, and the click
		// sentence says Check's sentence.
		{"default unreadable", stepViewOf(ready, on, nil, false, errors.New("down")), false, "Checking…"},
		{"open", stepViewOf(ready, on, nil, true, nil), true, "Catalog is already open."},
	}
	for _, c := range cases {
		if got := stepClickSentence(c.view.Action, c.open); got != c.want {
			t.Errorf("%s (%s): %q, want %q", c.name, c.view.Action, got, c.want)
		}
	}
	if v := stepViewOf(ready, on, nil, false, errors.New("down")); v.Action != "Check" || v.ChatDefault != "The chat default cannot be read now" {
		t.Fatalf("unreadable default row = %+v", v)
	}
}

// The known outcomes reach the person as sentences, with no raw error text;
// a lock is a neutral pointer to Settings.
func TestSetupStepFailureNoticesAreSentences(t *testing.T) {
	cases := map[error]string{
		fmt.Errorf("%w: %s", errStepFit, model.FitOutcomeUnavailable): "OpenAbstractions cannot tell now which model fits this PC. Open Models and choose Set up.",
		errStepQuestionClosed: "The question closed when this PC locked. Open Models and choose Set up.",
	}
	for err, want := range cases {
		n, ok := stepFailureNotice(err, "OpenCode")
		if !ok || n.Body != want || strings.Contains(n.Body, "conflict") || strings.Contains(n.Body, "unavailable") {
			t.Errorf("%v: %+v %v", err, n, ok)
		}
	}
	if n, _ := stepFailureNotice(errStepQuestionClosed, "OpenCode"); n.Title != "Set up OpenCode from Models" {
		t.Fatalf("a lock reads as a failure: %+v", n)
	}
	if n, _ := stepFailureNotice(errStepFit, ""); n.Title != "Couldn't finish setup" {
		t.Fatalf("no app read: %+v", n)
	}
	if _, ok := stepFailureNotice(errors.New("something else"), "OpenCode"); ok {
		t.Fatal("an unknown error was mapped")
	}
}

// An account the earlier Setup set up with Qwen3.6 35B, whose step journal
// holds a Not now from before Qwen4 became the recommendation, reads one
// row on arrival: the new recommended model and Switch, which runs the
// step. The recommended model itself, or Not now with no earlier model,
// keeps the usual row.
func TestStepRowOffersTheSwitchToQwen4(t *testing.T) {
	const qwen36 = "66bd7252ddae9808c545e9458b8edb7f856f37c9db4f7f09c13613059f1df472"
	journal := []byte(`{"plan_id":"` + qwen36 + `","approved":true,"effects":{"coding":{"phase":"verified"}}}`)
	declined := setup.StepState{Progress: "declined", Use: "code", At: "2026-11-28T08:28:27Z"}
	on := &applications.SignInStart{Runtime: true, Presenter: true}
	v := stepUpgradeView(stepViewOf(declined, on, nil, false, nil), declined, journal)
	if v.Model != "Qwen4 35B is the new recommended model" || v.Action != "Switch" ||
		stepClickSentence(v.Action, false) != "Answer the question in the window that opened." {
		t.Fatalf("row %+v", v)
	}
	current := []byte(`{"plan_id":"` + setup.CodingModelPlan().ID + `","approved":true}`)
	for name, raw := range map[string][]byte{"recommended": current, "none": nil} {
		if v := stepUpgradeView(stepViewOf(declined, on, nil, false, nil), declined, raw); v.Action != "Set up" {
			t.Fatalf("%s: row %+v", name, v)
		}
	}
}

// finishStepWorld makes runSetupStep run on a fresh account in a test state
// folder, with every question, notice and presenter start counted.
func finishStepWorld(t *testing.T) (question *setupQuestionSession, asked, noticed *int) {
	t.Helper()
	if err := setup.UseRuntimeState(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(setup.UseUserState)
	asked, noticed = new(int), new(int)
	plan := setup.CodingModelPlan()
	root := t.TempDir()
	panel := &servicePanel{
		codingController: &setup.ModelController{Plan: &plan, JournalPath: filepath.Join(root, "coding-model.json"), StageDir: root,
			ProviderRoot: root, LocalResults: true, Transfer: setup.PublicTransfer{LocalOnly: true}},
		setupFeatureCheck: func() (setup.FeatureStatus, error) { return setup.FeatureStatus{}, nil },
	}
	saved := []any{newStepPanel, setupStepNotify, stepPresenterLaunch, setupStepClaim, setupReconcileProviderRecords}
	t.Cleanup(func() {
		newStepPanel = saved[0].(func() *servicePanel)
		setupStepNotify = saved[1].(func(context.Context, setup.StepNotice) error)
		stepPresenterLaunch = saved[2].(func() error)
		setupStepClaim = saved[3].(func() (func(), bool, error))
		setupReconcileProviderRecords = saved[4].(func(context.Context) error)
	})
	newStepPanel = func() *servicePanel { return panel }
	setupStepNotify = func(context.Context, setup.StepNotice) error { *noticed++; return nil }
	stepPresenterLaunch = func() error { *noticed++; return nil }
	setupStepClaim = func() (func(), bool, error) { return func() {}, true, nil }
	setupReconcileProviderRecords = func(context.Context) error { return nil }
	question = &setupQuestionSession{
		report: func(context.Context, applications.SetupPresenterReceipt) (applications.SetupStepReport, error) {
			*asked++
			return applications.SetupStepReport{}, errors.New("the test answers no question")
		},
		present: func(context.Context, string, map[string]string) (bool, error) { *asked++; return false, nil },
	}
	return question, asked, noticed
}

// The core installer's Finish on an account with no app asks nothing,
// shows no notice and opens the Panel.
func TestTheCoresFinishAsksNothing(t *testing.T) {
	question, asked, noticed := finishStepWorld(t)
	open, err := runSetupStep(t.Context(), question, nil, true)
	if err != nil || !open || *asked != 0 || *noticed != 0 {
		t.Fatalf("Finish = open %v, %v; asked %d, notices %d", open, err, *asked, *noticed)
	}
}

// The sign-in after the core's Finish starts no setup step, so nothing is
// asked.
func TestTheSignInAfterTheCoresFinishAsksNothing(t *testing.T) {
	question, asked, noticed := finishStepWorld(t)
	if _, err := runSetupStep(t.Context(), question, nil, true); err != nil {
		t.Fatal(err)
	}
	launches := 0
	if err := resumeSetupStep(t.Context(), func() error { launches++; return nil }); err != nil || launches != 0 || *asked != 0 || *noticed != 0 {
		t.Fatalf("sign-in = %v; launches %d, asked %d, notices %d", err, launches, *asked, *noticed)
	}
}
