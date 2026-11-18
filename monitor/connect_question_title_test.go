package main

import (
	"path/filepath"
	"strings"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	askclient "github.com/openabstractions/abstraction-asks/go/client"
)

// The connect question's window names the app it is about, whether the
// runtime's own program or no program is recorded as the asker.
func TestConnectQuestionWindowNamesTheApp(t *testing.T) {
	program := platformProgram(`C:\Users\person\Tools\reader\reader.exe`)
	runtime := platformProgram(`C:\Program Files\OpenAbstractions\openabstractions.exe`)
	ownRuntime(t, runtime)
	slots := map[string]string{"program": program, "title": "Reader", "name": "reader", "requests": "Ask you questions",
		"purposes": "Ask you questions: To check with you"}
	q, ok := asks.Find(asks.ConnectKey)
	if !ok {
		t.Fatal("no connect question in the catalogue")
	}
	text, err := q.Render(asks.Ask{Asker: "openabstractions", Slots: slots})
	if err != nil {
		t.Fatal(err)
	}
	record := askclient.RecordMetadata{ID: "connect-q", Key: asks.ConnectKey, About: program, Asked: "2026-12-30T08:00:00Z",
		Text: text, Options: []string{"keep", "not_now"}}
	for _, asker := range []string{runtime, ""} {
		view := trayQuestionViewForContent(record, trayPublisher{}.forPrompt(nil), nil, asker, &askclient.CatalogueContent{Slots: slots})
		if view.Title != "Reader" {
			t.Errorf("asked by %q: the window title is %q, want the app's title Reader", asker, view.Title)
		}
	}
}

// A connect question whose title slot is empty names the program's file; a
// file name that could be taken for another app shows with its extension and
// "(not registered)". A question another program asks shows no app's title.
func TestConnectQuestionWindowGuardsTheFileName(t *testing.T) {
	runtime := platformProgram(`C:\Program Files\OpenAbstractions\openabstractions.exe`)
	ownRuntime(t, runtime)
	for _, c := range []struct{ file, want string }{
		{"Claude.exe", " (not registered)"},
		{"OpenAbstractions.exe", " (not registered)"},
		{"reader.exe", "reader"},
	} {
		program := platformProgram(`C:\Users\person\Tools\` + c.file)
		if strings.HasPrefix(c.want, " ") {
			// The program's own file name, as this system spells it.
			c.want = filepath.Base(program) + c.want
		}
		record := askclient.RecordMetadata{ID: "connect-q", Key: asks.ConnectKey, About: program}
		content := &askclient.CatalogueContent{Slots: map[string]string{"program": program, "title": ""}}
		if _, title, ok := connectAbout(record, content, runtime); !ok || title != c.want {
			t.Errorf("%s: the window title is %q (%t), want %q", c.file, title, ok, c.want)
		}
		stranger := platformProgram(`C:\Users\person\Tools\other.exe`)
		if _, title, ok := connectAbout(record, content, stranger); ok {
			t.Errorf("%s: a question another program asks named the app %q", c.file, title)
		}
	}
}

// ownRuntime makes runtime the runtime's own program for the test.
func ownRuntime(t *testing.T, runtime string) {
	t.Helper()
	saved := ownProgramTitles
	ownProgramTitles = func() []oaProgramTitle { return []oaProgramTitle{{runtime, oaProductTitle}} }
	t.Cleanup(func() { ownProgramTitles = saved })
}
