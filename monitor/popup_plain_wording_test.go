package main

import (
	asksapi "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"

	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	"github.com/openabstractions/abstraction-asks/go/catalogue"
	askclient "github.com/openabstractions/abstraction-asks/go/client"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// Architect ruling 2026-11-22, popup-style-and-asks: every Asks popup's
// question line names the app and the act in one sentence, and request
// codes, expiry times, keys, sources and links sit in Details. Each case
// renders its catalogue entry with the real catalogue and builds the popup
// through trayQuestionViewForContent, the view the Windows and macOS
// presenters and the Panel's Questions page show.
func TestPopupQuestionLineKeepsRequestFactsInDetails(t *testing.T) {
	const code, until = "0123456789abcdef", "2026-11-23T02:19:31Z"
	program := `C:\Users\person\AppData\Local\Programs\opencode\opencode.exe`
	type popupCase struct {
		name   string
		record askclient.RecordMetadata
		slots  map[string]string
		asker  string
		hidden []string
		shown  []string
	}
	render := func(key, asker string, slots map[string]string) string {
		q, ok := asks.Find(key)
		if !ok {
			t.Fatalf("catalogue key %s", key)
		}
		text, err := q.Render(asks.Ask{Asker: asker, Slots: slots})
		if err != nil {
			t.Fatalf("render %s: %v", key, err)
		}
		return text
	}
	record := func(id, key, asker string, slots map[string]string, options ...string) askclient.RecordMetadata {
		return askclient.RecordMetadata{ID: id, Key: key, Asker: asker, Asked: "2026-11-23T02:18:58Z", Options: options, Text: render(key, asker, slots)}
	}
	appQuestion := func(name, key string, slots map[string]string, hidden ...string) popupCase {
		if _, _, err := catalogue.ApplicationQuestion("opencode.exe", key, slots); err != nil {
			t.Fatalf("%s: the catalogue refuses the fixture slots: %v", key, err)
		}
		q, _ := asks.Find(key)
		return popupCase{name, record("q-"+name, key, "opencode.exe", slots, q.OptionNames()...), slots, program, hidden, nil}
	}
	commandSlots := map[string]string{"program": program, "operation": "Open ComfyUI", "operationmore": "", "command": "open", "code": code, "until": until}
	changeSlots := map[string]string{"requester": "OpenCode", "change": "send tasks to Claude", "program": program, "action": "abstraction.messages/send", "resource": "app:claude", "code": code, "until": until}
	logSlots := map[string]string{"code": code, "until": until}
	updateSlots := map[string]string{"members": "Claude integration and OpenCode", "membersmore": "", "memberslast": "", "code": code}
	pairSlots := map[string]string{
		"check": "123456", "peer": strings.Repeat("a", 64), "binding": "Studio",
		"given": "Chat requests through model server studio.", "givenmore": "",
		"received": "Chat requests through model server laptop.", "receivedmore": "",
		"givenreplacement": "", "receivedreplacement": "",
		"givensource": "studio at localhost:18080", "receivedsource": "laptop at localhost:18081",
		"code": code, "until": until,
	}
	cases := []popupCase{
		{"command-once", record("q-command", asks.ApplicationCommandOnceKey, "oa-opencode-integration.exe", commandSlots, "once", "refuse"), commandSlots, program, []string{code, until, program}, nil},
		{"rights-change", record("q-change", asks.RightsChangeKey, "openabstractions", changeSlots, "allow", "not_now"), changeSlots, program, []string{code, until, program, "abstraction.messages/send"}, nil},
		{"security-log", record("q-log", asks.SystemSecurityLogKey, "reader.exe", logSlots, "once", "refuse", "never"), logSlots, `C:\Tools\reader.exe`, []string{code, until}, nil},
		{"agent-update", record("q-update", asks.AgentUpdateKey, "openabstractions", updateSlots, "update", "not_now"), nil, "", []string{code}, nil},
		// The check code is the comparison itself and stays on the body;
		// the keys, permissions and sources sit in Details.
		{"pairing", record("q-pair", asks.PairingKey, "openabstractions", pairSlots, "once", "refuse"), pairSlots, "",
			[]string{code, until, strings.Repeat("a", 64), "localhost:18080", "localhost:18081", "Chat requests through model server studio.", "Chat requests through model server laptop.", "allows"},
			[]string{"Check that Studio shows 123 456."}},
		appQuestion("content-replace", "content.replace", map[string]string{"target": "notes.md", "replacement": "notes (edited).md", "code": code, "until": until}, code, until),
		appQuestion("rights-register", "rights.register", map[string]string{"rights": "abstraction.inference/complete, abstraction.jobs/submit"}, "abstraction.inference/complete"),
	}
	video := setup.VideoSetupFact(sdcppPackageOffer(t, "ltx-2.5"))
	videoSlots, err := asks.SetupFactSlots(asks.SetupQuestionFacts{Occurrence: strings.Repeat("b", 48), Requester: "OpenCode", RequestUse: "video", Video: &video})
	if err != nil {
		t.Fatal(err)
	}
	videoWords, err := asks.SetupQuestionPresentation(videoSlots)
	if err != nil {
		t.Fatal(err)
	}
	videoHidden := []string{"https://"}
	for _, source := range video.Sources {
		videoHidden = append(videoHidden, source.Repository)
	}
	cases = append(cases, popupCase{"setup-video", askclient.RecordMetadata{ID: "q-video", Key: asks.SetupModelsKey, About: videoSlots["occurrence"], Text: videoWords.Instruction, Options: []string{"setup", "not_now"}}, videoSlots, "", videoHidden, nil})

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var retained *asksapi.CatalogueContent
			if c.slots != nil {
				retained = &asksapi.CatalogueContent{Slots: c.slots}
			}
			view := trayQuestionViewForContent(c.record, trayPublisher{}, nil, c.asker, retained)
			line := view.Instruction
			if strings.TrimSpace(line) == "" || strings.Count(strings.TrimSuffix(line, "?"), "?") > 0 || !strings.HasSuffix(line, "?") {
				t.Fatalf("question line %q is not one plain question", line)
			}
			visible := []string{line, view.Content}
			if view.Permission != nil {
				visible = append(visible, view.Permission.Question, view.Permission.Scope, view.Permission.Content)
			}
			for _, words := range visible {
				for _, marker := range []string{"Request ", " expires ", "://"} {
					if strings.Contains(words, marker) {
						t.Fatalf("visible text %q carries %q", words, marker)
					}
				}
				for _, value := range c.hidden {
					if strings.Contains(words, value) {
						t.Fatalf("visible text %q carries %q", words, value)
					}
				}
			}
			for _, value := range c.hidden {
				if !strings.Contains(view.Details, value) {
					t.Fatalf("details lack %q:\n%s", value, view.Details)
				}
			}
			for _, value := range c.shown {
				if view.Content != value || view.Permission == nil || view.Permission.Scope != value || view.Permission.Content != value {
					t.Fatalf("body %q (permission %+v), want %q", view.Content, view.Permission, value)
				}
			}
		})
	}
}

// A question read without its retained slots still moves its closing
// request sentence into Details.
func TestPopupQuestionLineWithoutSlotsMovesRequestSentence(t *testing.T) {
	const code, until = "0123456789abcdef", "2026-11-23T02:19:31Z"
	q, _ := asks.Find(asks.SystemSecurityLogKey)
	text, err := q.Render(asks.Ask{Asker: "reader.exe", Slots: map[string]string{"code": code, "until": until}})
	if err != nil {
		t.Fatal(err)
	}
	view := trayQuestionViewForContent(askclient.RecordMetadata{ID: "q-log", Key: asks.SystemSecurityLogKey, Asker: "reader.exe", Text: text, Options: []string{"once", "refuse"}}, trayPublisher{}, nil, "", nil)
	if strings.Contains(view.Instruction, code) || strings.Contains(view.Instruction, until) || !strings.Contains(view.Details, "Request "+code+" expires "+until+".") {
		t.Fatalf("request sentence stayed visible: %q\n%s", view.Instruction, view.Details)
	}
}

// A catalogue question read without its retained slots whose line is a
// statement reads as one question naming the app and the act, in the style of
// the worded popups; the statement's values stay in Details.
func TestPopupQuestionLineWithoutSlotsAsksAQuestion(t *testing.T) {
	const code, until = "0123456789abcdef", "2026-11-23T02:19:31Z"
	program := `C:\Users\person\AppData\Local\Programs\opencode\opencode.exe`
	for _, c := range []struct {
		key, asker string
		slots      map[string]string
		line, body string
		details    []string
	}{
		{asks.SystemSecurityLogKey, "reader.exe", map[string]string{"code": code, "until": until},
			"Allow reader to read one page of the Windows Security log?", "Windows asks for administrator approval next.", nil},
		{"content.replace", "opencode.exe", map[string]string{"target": "notes.md", "replacement": "notes (edited).md", "code": code, "until": until},
			"Allow opencode to replace a saved item once?", "", []string{"notes.md", "notes (edited).md"}},
		{"rights.register", "opencode.exe", map[string]string{"rights": "abstraction.jobs/submit"},
			"Allow opencode to use these permissions?", "", []string{"abstraction.jobs/submit"}},
		{"download.reach", "opencode.exe", map[string]string{"host": "example.com"},
			"Allow opencode to download from example.com?", "", nil},
		{asks.ApplicationCommandOnceKey, "opencode.exe", map[string]string{"program": program, "operation": "Open ComfyUI", "operationmore": "", "command": "open", "code": code, "until": until},
			"Allow opencode to open ComfyUI this once?", "", []string{program, "Command open."}},
		{asks.RightsChangeKey, "openabstractions", map[string]string{"requester": "OpenCode", "change": "send tasks to Claude", "program": program, "action": "abstraction.messages/send", "resource": "app:claude", "code": code, "until": until},
			"Let OpenCode send tasks to Claude?", "", []string{program, "abstraction.messages/send", "app:claude"}},
	} {
		t.Run(c.key, func(t *testing.T) {
			q, ok := asks.Find(c.key)
			if !ok {
				t.Fatalf("catalogue key %s", c.key)
			}
			text, err := q.Render(asks.Ask{Asker: c.asker, Slots: c.slots})
			if err != nil {
				t.Fatal(err)
			}
			view := trayQuestionViewForContent(askclient.RecordMetadata{ID: "q-" + c.key, Key: c.key, Asker: c.asker, Text: text, Options: q.OptionNames()}, trayPublisher{}, nil, "", nil)
			if view.Instruction != c.line || view.Content != c.body {
				t.Fatalf("question %q body %q, want %q and %q", view.Instruction, view.Content, c.line, c.body)
			}
			for _, value := range append(c.details, code) {
				if value == code && c.slots["code"] == "" {
					continue
				}
				if !strings.Contains(view.Details, value) {
					t.Fatalf("details lack %q:\n%s", value, view.Details)
				}
			}
		})
	}
}

// A permission change the command line raised names the program that
// started it as its asker. A trusted publisher does not lift the question
// above yellow.
func TestACommandLineChangeIsAtMostYellow(t *testing.T) {
	program := `C:\Users\person\AppData\Local\AnthropicClaude\claude.exe`
	slots := map[string]string{"requester": "Claude", "change": "give OpenCode permission to download files", "program": program,
		"action": "abstraction.job/acceptance.submit", "resource": "job:download", "code": "0123456789abcdef", "until": "2026-12-22T12:00:00Z"}
	q, _ := asks.Find(asks.RightsChangeKey)
	text, err := q.Render(asks.Ask{Asker: "claude.exe", Slots: slots})
	if err != nil {
		t.Fatal(err)
	}
	record := askclient.RecordMetadata{ID: "q-cli", Key: asks.RightsChangeKey, Asker: "claude.exe", Asked: "2026-12-22T11:50:00Z", Options: []string{"allow", "not_now"}, Text: text}
	trusted := trayPublisher{Trusted: true, Subject: "publisher:anthropic", Description: "Claude"}
	if view := trayQuestionViewForContent(record, trusted, nil, program, &asksapi.CatalogueContent{Slots: slots}); view.Level != promptLevelYellow {
		t.Fatalf("a signed launcher's change question is %v, want yellow", view.Level)
	}
	if level := promptLevelFor(promptEvidence{Program: program, Publisher: trusted}); level != promptLevelBlue {
		t.Fatalf("the cap is the question's: the same publisher's own prompt reads %v", level)
	}
}

// sdcppPackageOffer is the stable-diffusion.cpp package's offer of model,
// from the models.json its installer places.
func sdcppPackageOffer(t *testing.T, model string) registration.ModelOffer {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "adopters", "sdcpp", "manifest", "models.json"))
	if err != nil {
		t.Fatal(err)
	}
	models, err := product.DecodePackageModels(raw)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(models.Offers, func(o registration.ModelOffer) bool { return o.Model == model })
	if i < 0 {
		t.Fatalf("the package offers no %s", model)
	}
	return models.Offers[i]
}
