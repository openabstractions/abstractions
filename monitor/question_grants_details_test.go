package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
)

// The window's Details list every request the runtime's list holds, in its
// order, once each and after the program's facts; a list that does not read
// keeps the slot's lines and says the full list could not be loaded.
func TestDetailsListTheFullListOfRequests(t *testing.T) {
	program := `C:\Users\person\AppData\Local\Programs\Editor\editor.exe`
	record, content := selfRegisteredFixture(t, asks.SelfRegisteredKey, map[string]string{"program": program, "title": "Editor",
		"requests": "use AI models; and 11 more, listed under Details", "purposes": "use AI models: To write code with you"})
	view := trayQuestionViewForContent(record, trayPublisher{}, nil, "", content)
	var lines []applications.QuestionGrantLine
	lines = append(lines, applications.QuestionGrantLine{Words: "use AI models", Purpose: "To write code with you"})
	for i := range 11 {
		lines = append(lines, applications.QuestionGrantLine{Words: fmt.Sprintf("read what is open in app %02d", i)})
	}
	read := func(_ context.Context, id string) ([]applications.QuestionGrantLine, error) {
		if id != record.ID {
			t.Fatalf("read the list of %s", id)
		}
		return lines, nil
	}
	full := selfRegisteredFullList(t.Context(), view, record, content, read)
	if strings.Count(full.Details, "use AI models: \u201cTo write code with you\u201d") != 1 || strings.Count(full.Details, "Editor will be able to:") != 1 {
		t.Fatalf("the slot's lines repeat:\n%s", full.Details)
	}
	for _, line := range lines[1:] {
		if !strings.Contains(full.Details, line.Words) {
			t.Fatalf("the Details lack %q:\n%s", line.Words, full.Details)
		}
	}
	if strings.Index(full.Details, "Program: ") > strings.Index(full.Details, "Editor will be able to:") {
		t.Fatalf("the list comes before the program's facts:\n%s", full.Details)
	}
	failed := selfRegisteredFullList(t.Context(), view, record, content, func(context.Context, string) ([]applications.QuestionGrantLine, error) {
		return nil, errors.New("unavailable list")
	})
	if !strings.HasSuffix(failed.Details, "Couldn't load the full list.") || !strings.Contains(failed.Details, "use AI models: \u201cTo write code with you\u201d") {
		t.Fatalf("the Details of a list that does not read:\n%s", failed.Details)
	}
}
