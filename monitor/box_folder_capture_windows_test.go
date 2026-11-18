//go:build !panel

package main

import (
	asksapi "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"

	"os"
	"path/filepath"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	askclient "github.com/openabstractions/abstraction-asks/go/client"
	"github.com/openabstractions/abstraction-storage/go/layout"
	"github.com/openabstractions/abstractions/monitor/win"
)

// Opt-in: OA_BOX_FOLDER_CAPTURE=<folder> shows the box folder popup for a
// fixture record about Projects\site under the person's home, through the
// presenter's own view, and captures it as box-folder.png and, with Show
// details pressed, box-folder-details.png. It closes each popup without
// answering; nothing reaches a runtime.
func TestBoxFolderPopupCapture(t *testing.T) {
	dir := os.Getenv("OA_BOX_FOLDER_CAPTURE")
	if dir == "" {
		t.Skip("OA_BOX_FOLDER_CAPTURE=<folder> captures the box folder popup")
	}
	if !win.InteractiveDesktop() {
		t.Skip("needs an unlocked desktop")
	}
	home, err := layout.AccountHome()
	if err != nil {
		t.Skip("no home folder")
	}
	folder := filepath.Join(home, "Projects", "site")
	display := asks.BoxDisplay{Subject: "box:opencode/0123456789abcdef", App: "OpenCode", Folder: "site", Workspace: folder}
	slots := display.Slots()
	slots["box"], slots["folder"] = display.Subject, folder
	record := askclient.RecordMetadata{ID: "box-folder", Asker: "openabstractions.exe", Key: asks.BoxFolderChangeKey, About: folder,
		Text: "openabstractions.exe asks to let " + display.Subject + " change files in " + folder, Asked: "2026-11-24T09:00:00Z", Options: []string{"allow", "refuse"}}
	view := trayQuestionViewForContent(record, trayPublisher{Prompt: true}, nil, `C:\Program Files\OpenAbstractions\openabstractions.exe`, &asksapi.CatalogueContent{Slots: slots})
	t.Logf("instruction=%q content=%q details=%q choices=%+v", view.Instruction, view.Content, view.Details, view.Choices)
	capturePopup(t, view, filepath.Join(dir, "box-folder.png"))
	capturePopupExpanded(t, view, filepath.Join(dir, "box-folder-details.png"))
}
