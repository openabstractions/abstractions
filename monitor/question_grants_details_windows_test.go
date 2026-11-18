//go:build windows && !panel

package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	askclient "github.com/openabstractions/abstraction-asks/go/client"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
)

// The Windows window an app's question opens shows the full list under
// Details, and the sentence that says when the list did not read.
func TestWindowDetailsShowTheFullListOfRequests(t *testing.T) {
	program := `C:\Users\person\AppData\Local\Programs\Editor\editor.exe`
	record, content := selfRegisteredFixture(t, asks.SelfRegisteredKey, map[string]string{"program": program, "title": "Editor",
		"requests": "use AI models; and 2 more, listed under Details", "purposes": "use AI models: To write code with you"})
	view := trayQuestionViewForContent(record, trayPublisher{}, nil, "", content)
	lines := []applications.QuestionGrantLine{{Words: "use AI models", Purpose: "To write code with you"}, {Words: "read what is open in Sketch"}, {Words: "ask you questions"}}
	full := selfRegisteredFullList(t.Context(), view, record, content, func(context.Context, string) ([]applications.QuestionGrantLine, error) { return lines, nil })
	native, err := trayWindowsQuestionPrompt(full)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Editor will be able to:", "use AI models: \u201cTo write code with you\u201d", "read what is open in Sketch", "ask you questions"} {
		if !strings.Contains(native.Details, want) {
			t.Fatalf("the window's Details lack %q:\n%s", want, native.Details)
		}
	}
	failed := selfRegisteredFullList(t.Context(), view, record, content, func(context.Context, string) ([]applications.QuestionGrantLine, error) {
		return nil, errors.New("unavailable list")
	})
	if native, err = trayWindowsQuestionPrompt(failed); err != nil || !strings.HasSuffix(native.Details, "Couldn't load the full list.") {
		t.Fatalf("the window's Details of a list that does not read: %v\n%s", err, native.Details)
	}
}

// In every question family the window's Details are the view's Details,
// also when a step changes them after the view's card was built.
func TestWindowDetailsAreTheViewsDetailsInEveryFamily(t *testing.T) {
	card := &trayPermissionPresentation{Instruction: "Allow?", Question: "Allow?", Details: "built"}
	for _, prompt := range []trayQuestionPresentation{
		{presentation: nativeQuestionGeneric, Title: "OpenAbstractions", Instruction: "Allow?", Details: "built"},
		{presentation: nativeQuestionAppChoice, Title: "OpenAbstractions", Instruction: "Allow?", Details: "built"},
		consentDisplayView(trayQuestionPresentation{presentation: nativeQuestionConsent, Title: "OpenAbstractions", Instruction: "Allow?", Details: "built"}, trayPublisher{}),
		{presentation: nativeQuestionPairing, Title: "OpenAbstractions", Instruction: "Pair?", Details: "built", Permission: card},
	} {
		prompt.Details = "changed after the card"
		native, err := trayWindowsQuestionPrompt(prompt)
		if err != nil {
			t.Fatal(prompt.presentation, err)
		}
		if native.Details != trayDialogText(prompt.Details) {
			t.Fatalf("family %v shows %q under Details, the view holds %q", prompt.presentation, native.Details, prompt.Details)
		}
	}
}

// The first-spend window shows the spend question's heading and body.
func TestFirstSpendWindowShowsTheSpendQuestion(t *testing.T) {
	opencode := `C:\Users\person\AppData\Local\Programs\opencode\opencode.exe`
	record := firstUseFixture("spend", opencode, "abstraction.credentials/apply", "credential:oa-panel-deepseek")
	permission := &askclient.PermissionRequest{Targets: []askclient.PermissionTarget{{Account: "account", Program: opencode, Action: "abstraction.credentials/apply", Resource: "credential:oa-panel-deepseek"}}}
	spend := firstSpendPrompt(t.Context(), trayQuestionViewForPermission(record, trayPublisher{}.forPrompt(nil), permission), permission,
		func(context.Context, string) (spendLimit, bool) {
			return spendLimit{Label: "DeepSeek", Micros: 5_000_000}, true
		})
	native, err := trayWindowsQuestionPrompt(spend)
	if err != nil {
		t.Fatal(err)
	}
	if native.Instruction != trayDialogText(spend.Instruction) || native.Content != trayDialogText(spend.Content) {
		t.Fatalf("the window shows %q / %q, the spend question is %q / %q", native.Instruction, native.Content, spend.Instruction, spend.Content)
	}
}
