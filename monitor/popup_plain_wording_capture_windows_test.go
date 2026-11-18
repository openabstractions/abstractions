//go:build !panel

package main

import (
	asksapi "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"

	"os"
	"path/filepath"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	askclient "github.com/openabstractions/abstraction-asks/go/client"
	"github.com/openabstractions/abstractions/monitor/win"
)

// Opt-in: OA_POPUP_PLAIN_CAPTURE=<folder> shows the popup of each catalogue
// question the Questions page words with the popup's own view (architect
// ruling 2026-11-22, popup-style-and-asks), captures it as <key>.png and with
// Show details pressed as <key>-details.png, and closes it without
// answering. The popups are fixtures in this test process.
func TestPopupPlainWordingCapture(t *testing.T) {
	dir := os.Getenv("OA_POPUP_PLAIN_CAPTURE")
	if dir == "" {
		t.Skip("OA_POPUP_PLAIN_CAPTURE=<folder> captures the plain-worded catalogue popups")
	}
	if !win.InteractiveDesktop() {
		t.Skip("needs an unlocked desktop")
	}
	const code, until = "0123456789abcdef", "2026-11-24T15:30:00Z"
	program := `C:\Users\person\AppData\Local\Programs\opencode\opencode.exe`
	for _, c := range []struct {
		key, asker, askerProgram string
		slots                    map[string]string
	}{
		{asks.ApplicationCommandOnceKey, "oa-opencode-integration.exe", program,
			map[string]string{"program": program, "operation": "Open ComfyUI", "operationmore": "", "command": "open", "code": code, "until": until}},
		{asks.RightsChangeKey, "openabstractions", "",
			map[string]string{"requester": "OpenCode", "change": "send tasks to Claude", "program": program, "action": "abstraction.messages/send", "resource": "app:claude", "code": code, "until": until}},
		{asks.SystemSecurityLogKey, "reader.exe", `C:\Tools\reader.exe`, map[string]string{"code": code, "until": until}},
		{"content.replace", "opencode.exe", program, map[string]string{"target": "notes.md", "replacement": "notes (edited).md", "code": code, "until": until}},
		{"rights.register", "opencode.exe", program, map[string]string{"rights": "abstraction.jobs/submit"}},
		{"download.reach", "opencode.exe", program, map[string]string{"host": "example.com"}},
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
			record := askclient.RecordMetadata{ID: "q-" + c.key, Key: c.key, Asker: c.asker, Asked: "2026-11-24T15:25:00Z", Text: text, Options: q.OptionNames()}
			view := trayQuestionViewForContent(record, trayPublisher{}, nil, c.askerProgram, &asksapi.CatalogueContent{Slots: c.slots})
			t.Logf("heading=%q body=%q details=%q", view.Instruction, view.Content, view.Details)
			capturePopup(t, view, filepath.Join(dir, c.key+".png"))
			capturePopupExpanded(t, view, filepath.Join(dir, c.key+"-details.png"))
		})
	}
}
