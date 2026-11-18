package main

import (
	asksapi "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"

	"os"
	"path/filepath"
	"strings"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	askclient "github.com/openabstractions/abstraction-asks/go/client"
)

// selfRegisteredFixture is a recorded self-registration question with its
// retained slots, as the runtime records it.
func selfRegisteredFixture(t *testing.T, key string, slots map[string]string) (askclient.RecordMetadata, *asksapi.CatalogueContent) {
	t.Helper()
	question, ok := asks.Find(key)
	if !ok {
		t.Fatal("no catalogue question", key)
	}
	text, err := question.Render(asks.Ask{Key: key, Slots: slots})
	if err != nil {
		t.Fatal(err)
	}
	return askclient.RecordMetadata{ID: "q1", Key: key, Asker: "openabstractions", About: slots["program"], Text: text,
		Options: question.OptionNames(), Asked: "2026-12-23T10:00:00Z"}, &asksapi.CatalogueContent{Slots: slots}
}

// The window and the Questions line take their words from the
// catalogue: the heading names the app, the body lists each request and
// ends with the Apps page sentence, and the app's own sentences sit only in
// the details under their label, after every line about the program, its
// publisher and an unsigned file. Not now stays the default. A record asked
// before the question listed requests keeps its old words.
// OA_QUESTION_WORDS=<folder> writes each window's words as text.
func TestSelfRegisteredWindowShowsTheRuledWords(t *testing.T) {
	program := `C:\Users\person\AppData\Local\Programs\Editor\editor.exe`
	signed := trayPublisher{Subject: "Example Software", Trusted: true}
	cases := []struct {
		name, key string
		slots     map[string]string
		publisher trayPublisher
		body      []string
		inDetails []string
		notInBody string
	}{
		{"few-requests", asks.SelfRegisteredKey, map[string]string{"program": program, "title": "Editor",
			"requests": "ask you questions; list available AI models",
			"purposes": "ask you questions: To confirm before it changes files; list available AI models: To pick a model for you"}, signed,
			[]string{"Editor will be able to:", "ask you questions", "list available AI models", "", "You can turn it off on the Apps page in OpenAbstractions."},
			[]string{"Program: " + program, "Publisher: Example Software", "Editor will be able to:", "ask you questions: \u201cTo confirm before it changes files\u201d"}, "To pick a model"},
		{"many-requests-unsigned", asks.SelfRegisteredKey, map[string]string{"program": program, "title": "Editor",
			"requests": "ask you questions; list available AI models; use AI models; and 9 more, listed under Details",
			"purposes": "use AI models: To write code with you"}, trayPublisher{},
			[]string{"Editor will be able to:", "ask you questions", "list available AI models", "use AI models", "and 9 more, listed under Details", "", "You can turn it off on the Apps page in OpenAbstractions."},
			[]string{"Program: " + program, "This program is unsigned. Allow it only if you installed it yourself.", "Windows cannot confirm who made this program", "Editor will be able to:", "use AI models: \u201cTo write code with you\u201d"}, "To write code"},
		{"no-requests", asks.SelfRegisteredNoRequestsKey, map[string]string{"program": program, "title": "Editor"}, signed,
			[]string{"You can turn it off on the Apps page in OpenAbstractions."},
			[]string{"Program: " + program, "Publisher: Example Software"}, "will be able to"},
	}
	dir := os.Getenv("OA_QUESTION_WORDS")
	for _, c := range cases {
		record, content := selfRegisteredFixture(t, c.key, c.slots)
		view := trayQuestionViewForContent(record, c.publisher, nil, "", content)
		if view.Instruction != "Let Editor use OpenAbstractions?" || view.Default != "not_now" || view.Dismiss != trayNotNow {
			t.Fatalf("%s: heading %q default %q", c.name, view.Instruction, view.Default)
		}
		if want := strings.Join(c.body, "\n"); view.Content != want || strings.Contains(view.Content, c.notInBody) {
			t.Fatalf("%s: body %q, want %q", c.name, view.Content, want)
		}
		for _, line := range c.inDetails {
			if !strings.Contains(view.Details, line) {
				t.Fatalf("%s: details lack %q:\n%s", c.name, line, view.Details)
			}
		}
		if strings.Index(view.Details, "Editor will be able to:") >= 0 && strings.Index(view.Details, "Editor will be able to:") < strings.Index(view.Details, "Program: ") {
			t.Fatalf("%s: the app's words come before the program's facts", c.name)
		}
		var labels []string
		for _, choice := range view.Choices {
			labels = append(labels, choice.Label)
		}
		if strings.Join(labels, "|") != "Allow|Not now" {
			t.Fatalf("%s: buttons %v", c.name, labels)
		}
		if _, sentence, ok := selfRegisteredWords(record, "", content); !ok || sentence != "Let Editor use OpenAbstractions?" {
			t.Fatalf("%s: Questions line %q", c.name, sentence)
		}
		if dir != "" {
			text := "Title: " + view.Title + "\nHeading: " + view.Instruction + "\n\nBody:\n" + view.Content + "\n\nDetails:\n" + view.Details +
				"\n\nButtons: " + strings.Join(labels, " / ") + " (default and close: Not now)\n"
			if err := os.WriteFile(filepath.Join(dir, c.name+".txt"), []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	// A record from before: its text does not render from its slots, so the
	// window keeps the words it had.
	record, content := selfRegisteredFixture(t, asks.SelfRegisteredKey, cases[0].slots)
	record.Text = program + " added itself to OpenAbstractions as Editor. Keep it?"
	content.Slots = map[string]string{"program": program, "title": "Editor"}
	old := trayQuestionViewForContent(record, signed, nil, "", content)
	if old.Instruction != "Let Editor work with OpenAbstractions?" || old.Content != "" || len(old.Choices) == 0 {
		t.Fatalf("an old record: %+v", old)
	}
}
