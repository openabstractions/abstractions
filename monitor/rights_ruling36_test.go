package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Ruling 36 (RULINGS-2026-11-24-backlog-batch): Answering access names its
// 30-day lapse, the one-question delegation shows no lifetime, and the
// general editor points to Answering access for the answer-for-you permission.
func TestRightsPageAnsweringAccessNamesLapse(t *testing.T) {
	// Answering access opens under More, as an expander.
	section := rightsPage[strings.Index(rightsPage, `<details id="assistant"`):]
	section = section[:strings.Index(section, `<details id="rights-advanced"`)]
	if !strings.Contains(section, `Stays on until you stop it.`) {
		t.Fatal("Answering access lacks the 30-day lapse line")
	}
}

func TestRightsPageDelegationShowsNoLifetime(t *testing.T) {
	for _, word := range []string{"time-limited", "five minutes", "5 minutes", "five-minute"} {
		if strings.Contains(rightsPage, word) {
			t.Fatalf("Permissions page shows a delegation lifetime: %q", word)
		}
	}
	if !strings.Contains(rightsPage, `Answered through Answering access. Check Permissions to see what's allowed.`) {
		t.Fatal("delegated answer state changed unexpectedly")
	}
}

func TestRightsEditorPointsAnswerForYouToAnsweringAccess(t *testing.T) {
	for _, want := range []string{
		`answerForYouAction='abstraction.asks/question.answer'`,
		`answerForYouText='Use Answering access to let an app answer for you.'`,
		`a.href='#assistant'`,
		`if(r.Outcome==='invalid'&&answerForYouAllow(e)){showAnswerForYou();return}`,
		`catch(err){if(answerForYouAllow(e)){showAnswerForYou();return}`,
	} {
		if !strings.Contains(rightsPage, want) {
			t.Fatalf("editor lacks %q", want)
		}
	}
}

// OA_RULING36_RENDER=<dir> writes the Permissions page markup for review.
func TestRightsPageRenderForReview(t *testing.T) {
	dir := os.Getenv("OA_RULING36_RENDER")
	if dir == "" {
		t.Skip("set OA_RULING36_RENDER to render")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, os.Getenv("OA_RULING36_NAME")), []byte(rightsPage), 0o644); err != nil {
		t.Fatal(err)
	}
}
