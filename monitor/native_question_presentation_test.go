package main

import (
	asksapi "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"

	"encoding/json"
	asks "github.com/openabstractions/abstraction-asks/go"
	askclient "github.com/openabstractions/abstraction-asks/go/client"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type setupRouteWordingFixture struct {
	Name        string            `json:"name"`
	Facts       map[string]string `json:"facts"`
	Title       string            `json:"title"`
	Instruction string            `json:"instruction"`
	Details     string            `json:"details"`
}

func setupRouteWordingFixtures(t *testing.T) []setupRouteWordingFixture {
	t.Helper()
	raw, err := os.ReadFile("internal/setup/testdata/setup_question_wording.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixtures []setupRouteWordingFixture
	if err := json.Unmarshal(raw, &fixtures); err != nil {
		t.Fatal(err)
	}
	if len(fixtures) != 5 {
		t.Fatalf("wording cases=%d", len(fixtures))
	}
	return fixtures
}
func setupRouteWordingView(t *testing.T, f setupRouteWordingFixture) trayQuestionPresentation {
	t.Helper()
	slots := maps.Clone(f.Facts)
	slots["occurrence"] = strings.Repeat("a", 48)
	record := askclient.RecordMetadata{ID: "setup-occurrence", Key: asks.SetupModelsKey, About: slots["occurrence"], Text: f.Instruction, Options: []string{"setup", "not_now"}}
	return trayQuestionViewForContent(record, trayPublisher{}, nil, "", &asksapi.CatalogueContent{Slots: slots})
}
func catalogueNativeQuestionFixture(t *testing.T, question asks.Question) trayQuestionPresentation {
	t.Helper()
	if question.Key == asks.ProgramReviewKey {
		record, retained := unsignedReviewFixture(t)
		return trayQuestionViewForContent(record, trayPublisher{}, nil, "", retained)
	}
	if question.Key == asks.SetupModelsKey {
		return setupRouteWordingView(t, setupRouteWordingFixtures(t)[0])
	}
	record := askclient.RecordMetadata{ID: "catalogue-occurrence", Key: question.Key, Text: question.Text, About: "recorded target"}
	for _, option := range question.Options {
		record.Options = append(record.Options, option.Name)
	}
	return trayQuestionViewForAsker(record, trayPublisher{}, nil, "")
}

func programReviewNativeFixture(t *testing.T, cause string, supported bool) trayQuestionPresentation {
	t.Helper()
	return programReviewNativeView(t, asks.ProgramReviewTarget{Program: `C:\fixture\provider.exe`, Revision: "current", FileKey: "fixture-native-file", Image: strings.Repeat("a", 64), Spec: strings.Repeat("b", 64), Cause: cause, Supported: supported})
}

func programReviewNativeView(t *testing.T, targets ...asks.ProgramReviewTarget) trayQuestionPresentation {
	t.Helper()
	slots, err := asks.ProgramReviewSlots(asks.ProgramReviewFacts{Targets: targets})
	if err != nil {
		t.Fatal(err)
	}
	_, instruction, _, err := asks.ProgramReviewPresentation(slots)
	if err != nil {
		t.Fatal(err)
	}
	record := askclient.RecordMetadata{ID: "group", Key: asks.ProgramReviewKey, About: slots["occurrence"], Text: instruction, Options: asks.ProgramReviewOptions(slots)}
	return trayQuestionViewForContent(record, trayPublisher{}, nil, "", &asksapi.CatalogueContent{Slots: slots})
}

func TestProgramReviewNamedToolsKeepNativeRoute(t *testing.T) {
	first := asks.ProgramReviewTarget{Program: `C:\fixture\lemonaded.exe`, Revision: "one", FileKey: "first-file",
		Image: strings.Repeat("a", 64), Spec: strings.Repeat("b", 64), Cause: "identity:unavailable", Supported: true, Title: "Lemonade"}
	diffusers := first
	diffusers.Program, diffusers.Revision, diffusers.FileKey, diffusers.Title = `C:\fixture\pytorchd.exe`, "two", "second-file", "Diffusers"
	view := programReviewNativeView(t, first, diffusers)
	selection, err := selectNativeQuestionPresentation(view)
	if err != nil || !selection.consent || view.panelOnly || view.Default != "not_now" || view.Dismiss != "not_now" ||
		len(view.Choices) != 2 || view.Choices[0] != (trayQuestionChoice{Option: "keep", Label: "Use them"}) ||
		view.Choices[1] != (trayQuestionChoice{Option: "not_now", Label: "Not now"}) {
		t.Fatalf("named tools lost native consent: %+v %v", view, err)
	}
	for _, text := range []string{"Lemonade (lemonaded.exe)", "Diffusers (pytorchd.exe)", "provide services to OpenAbstractions?"} {
		if !strings.Contains(view.Instruction, text) {
			t.Errorf("native question %q missing %q", view.Instruction, text)
		}
	}
	if !strings.Contains(view.Details, "couldn't be checked") || strings.Contains(view.Instruction, `C:\fixture`) {
		t.Fatal("technical facts escaped the disclosure", view)
	}
	single := programReviewNativeView(t, diffusers)
	if single.panelOnly || single.Choices[0] != (trayQuestionChoice{Option: "keep", Label: "Use it"}) {
		t.Fatal("a named Diffusers review lost its single-program native choice", single)
	}
}

func TestProgramReviewUnnamedOptionsAndFiles(t *testing.T) {
	for _, test := range []struct {
		cause     string
		supported bool
		options   string
	}{{"shipped:unrecorded", true, "keep,not_now"}, {"shipped:hash-mismatch", true, "keep,repair,not_now"}, {"identity:unavailable", false, "not_now"}} {
		view := programReviewNativeFixture(t, test.cause, test.supported)
		options := []string{}
		for _, choice := range view.Choices {
			options = append(options, choice.Option)
			if choice.Option == "keep" && choice.Label != "Use it" || choice.Option == "repair" && choice.Label != "Repair" {
				t.Fatal(choice)
			}
		}
		want := "provider.exe changed after an update."
		if test.supported {
			want += " Keep allowing it to provide services to OpenAbstractions?"
		}
		if strings.Join(options, ",") != test.options || view.Default != "not_now" || !view.panelOnly || view.Instruction != want ||
			view.Content != "" || !strings.Contains(view.Details, `C:\fixture\provider.exe`) {
			t.Fatal(view)
		}
		if _, err := selectNativeQuestionPresentation(view); err == nil {
			t.Fatal("an unnamed review took the native route")
		}
	}
}

// Exercise the actual catalogue producer and bridge, rather than a second
// hand-maintained list of privileged keys or an isolated renderer fixture.
func TestQuestionPresentationCatalogueToNativeBridge(t *testing.T) {
	for _, question := range asks.Questions {
		t.Run(question.Key, func(t *testing.T) {
			view := catalogueNativeQuestionFixture(t, question)
			selection, err := selectNativeQuestionPresentation(view)
			if err != nil || selection.consent != asks.RuntimeOnlyKey(question.Key) {
				t.Fatalf("catalogue producer missing route: %+v %v", selection, err)
			}
			if view.presentation != asks.PresentationForQuestion(question.Key) {
				t.Fatal("Asks family lost")
			}
			bridge, frames := nativeBridgeFixture(t)
			bridge.session(true)
			done := make(chan error, 1)
			go func() { _, err := bridge.Ask(testOccurrence(view)); done <- err }()
			frame := nextNativeFrame(t, frames, "question")
			if frame.Prompt.PermissionPrompt != asks.RuntimeOnlyKey(question.Key) || frame.Prompt.PairingPrompt != (view.presentation == nativeQuestionPairing) {
				t.Fatal("native bridge changed declared family")
			}
			if err := bridge.accept(nativeAsksReply{Kind: "close", ID: frame.ID}, nil); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestSetupQuestionFrozenWordingThroughNativeBridge(t *testing.T) {
	for _, fixture := range setupRouteWordingFixtures(t) {
		t.Run(fixture.Name, func(t *testing.T) {
			view := setupRouteWordingView(t, fixture)
			bridge, frames := nativeBridgeFixture(t)
			bridge.session(true)
			done := make(chan error, 1)
			go func() { _, err := bridge.Ask(testOccurrence(view)); done <- err }()
			frame := nextNativeFrame(t, frames, "question")
			if frame.Prompt == nil || !frame.Prompt.PermissionPrompt || frame.Prompt.PairingPrompt || frame.Prompt.Title != "OpenAbstractions" || frame.Prompt.Instruction != fixture.Title || frame.Prompt.Content != fixture.Instruction || frame.Prompt.Details != fixture.Details {
				t.Fatal("shared bridge changed frozen wording or family", frame.Prompt)
			}
			if err := bridge.accept(nativeAsksReply{Kind: "close", ID: frame.ID}, nil); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
	// Metadata alone supplies neither the retained disclosures nor a family
	// fallback through which the person could answer a coarser question.
	view := trayQuestionViewForAsker(askclient.RecordMetadata{Key: asks.SetupModelsKey, Options: []string{"setup", "not_now"}}, trayPublisher{}, nil, "")
	if _, err := selectNativeQuestionPresentation(view); err == nil {
		t.Fatal("Setup without retained content selected a native family")
	}
}

func TestQuestionPresentationRejectsMissingAndContradictoryFamily(t *testing.T) {
	for _, view := range []trayQuestionPresentation{
		{},
		{presentation: nativeQuestionConsent},
		{presentation: nativeQuestionGeneric, Permission: &trayPermissionPresentation{}},
		{presentation: nativeQuestionAppChoice, Permission: &trayPermissionPresentation{}},
	} {
		if _, err := selectNativeQuestionPresentation(view); err == nil {
			t.Fatal("invalid family accepted")
		}
		bridge, _ := nativeBridgeFixture(t)
		bridge.session(true)
		if _, err := bridge.Ask(testOccurrence(view)); err == nil {
			t.Fatal("bridge accepted invalid family")
		}
	}
}

// A program the person never allowed, whose file has not changed, gets the
// first question: Allow <title> to provide models, with Allow and Not now.
// The same program after its file changed keeps the review's words.
func TestProgramReviewFirstQuestionSaysAllow(t *testing.T) {
	// The icon is read only from an absolute local path on this system.
	program := filepath.Join(t.TempDir(), "lemonaded.exe")
	target := asks.ProgramReviewTarget{Program: program, Revision: "one", FileKey: "first-file",
		Image: strings.Repeat("a", 64), Spec: strings.Repeat("b", 64), Cause: asks.ProgramReviewFirst, Supported: true, Title: "Lemonade"}
	view := programReviewNativeView(t, target)
	if view.Instruction != "Allow Lemonade to provide models?" || len(view.Choices) != 2 ||
		view.Choices[0] != (trayQuestionChoice{Option: "keep", Label: "Allow"}) || view.Choices[1] != (trayQuestionChoice{Option: "not_now", Label: "Not now"}) {
		t.Fatalf("first question: %q %+v", view.Instruction, view.Choices)
	}
	if card := view.Permission; card == nil || card.Requester != "Lemonade" || card.RequesterProgram != program ||
		card.Publisher != "Publisher not verified." || view.Title != "Lemonade" || view.Level != promptLevelYellow {
		t.Fatalf("first question sender: %+v level %v", view.Permission, view.Level)
	}
	target.Publisher = "Advanced Micro Devices, Inc."
	signed := programReviewNativeView(t, target)
	if card := signed.Permission; card.Requester != "Lemonade" || card.Publisher != "" || signed.Level != promptLevelBlue ||
		!strings.HasPrefix(signed.Details, "Publisher: Advanced Micro Devices, Inc. (verified)") {
		t.Fatalf("signed first question sender: %+v %q level %v", card, signed.Details, signed.Level)
	}
	target.Publisher = ""
	target.Cause = "approval:pending"
	changed := programReviewNativeView(t, target)
	if !strings.HasPrefix(changed.Instruction, "Keep allowing Lemonade (lemonaded.exe)") || changed.Choices[0].Label != "Use it" {
		t.Fatalf("changed review: %q %+v", changed.Instruction, changed.Choices)
	}
}
