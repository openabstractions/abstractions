package main

import (
	asksapi "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"

	"path/filepath"
	"strings"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	askclient "github.com/openabstractions/abstraction-asks/go/client"
	"github.com/openabstractions/abstraction-storage/go/layout"
)

const popupTestBox = "box:opencode/0123456789abcdef"

func popupBoxDisplay(workspace string) asks.BoxDisplay {
	return asks.BoxDisplay{Subject: popupTestBox, App: "OpenCode", Folder: "site", Workspace: workspace}
}

// A first-use question about a box names OpenCode in its heading, says in one
// sentence which folder it works in, and keeps the workspace's path and where
// the answer applies behind Show details (box admission ruling of
// 2026-11-23, §4.6).
func TestABoxFirstUsePopupNamesTheAppAndItsFolder(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "Projects", "site")
	display := popupBoxDisplay(workspace)
	record := firstUseFixture("boxed", "box:opencode", "abstraction.model/lookup", "hf")
	record.Asker = display.Name()
	permission := &askclient.PermissionRequest{Targets: []askclient.PermissionTarget{{Account: "account", Program: "box:opencode", Action: "abstraction.model/lookup", Resource: "hf"}}}
	retained := &asksapi.CatalogueContent{Slots: display.Slots(), Permission: permission}
	view := trayQuestionViewForContent(record, trayPublisher{Prompt: true}, permission, "", retained)
	if !strings.HasPrefix(view.Instruction, "Allow OpenCode to ") || strings.Contains(view.Instruction, "box:") {
		t.Fatalf("heading %q", view.Instruction)
	}
	if view.Content != "OpenCode is working in site." {
		t.Fatalf("body %q", view.Content)
	}
	for _, detail := range []string{"Workspace: " + workspace, "Applies to OpenCode in every folder it works in."} {
		if !strings.Contains(view.Details, detail) {
			t.Fatalf("details lack %q:\n%s", detail, view.Details)
		}
	}
	if strings.Contains(view.Details, "Applies to this app, this action and this resource.") || view.Permission == nil || view.Permission.RequesterProgram != "" {
		t.Fatalf("a box's first use kept the per-app scope or an icon program: %+v", view.Permission)
	}
	// The question without a pinned display still names the app.
	plain := trayQuestionViewForContent(record, trayPublisher{Prompt: true}, permission, "", nil)
	if !strings.HasPrefix(plain.Instruction, "Allow OpenCode to ") || strings.Contains(plain.Content, "working in") {
		t.Fatalf("unpinned heading %q body %q", plain.Instruction, plain.Content)
	}
}

// The folder question asks whether OpenCode may change files in the folder
// named relative to the person's home, says which folder OpenCode works in,
// and keeps the paths and where the answer applies behind Show details, with
// Allow and Don't allow (ruling 31(a) of 2026-11-24). The home folder is the
// one the operating system records (layout.AccountHome).
func TestABoxFolderPopupNamesTheAppTheFolderAndWhereItApplies(t *testing.T) {
	home, err := layout.AccountHome()
	if err != nil {
		t.Skip("no home folder")
	}
	folder := filepath.Join(home, "Documents", "notes")
	workspace := filepath.Join(filepath.VolumeName(home)+string(filepath.Separator), "Projects", "site")
	slots := popupBoxDisplay(workspace).Slots()
	slots["box"], slots["folder"] = popupTestBox, folder
	record := askclient.RecordMetadata{ID: "folder", Asker: "openabstractions.exe", Key: asks.BoxFolderChangeKey, About: folder,
		Text: "openabstractions.exe asks to let " + popupTestBox + " change files in " + folder, Asked: "2026-11-23T09:00:00Z", Options: []string{"allow", "refuse"}}
	view := trayQuestionViewForContent(record, trayPublisher{Prompt: true}, nil, `C:\Program Files\OpenAbstractions\openabstractions.exe`, &asksapi.CatalogueContent{Slots: slots})
	if want := "Allow OpenCode to change files in " + filepath.Join("Documents", "notes") + "?"; view.Instruction != want {
		t.Fatalf("heading %q, want %q", view.Instruction, want)
	}
	if view.Content != "OpenCode is working in site." {
		t.Fatalf("body %q", view.Content)
	}
	for _, detail := range []string{"Folder: " + folder, "Workspace: " + workspace, "Applies to OpenCode in " + filepath.Join("Projects", "site") + " until you remove it."} {
		if !strings.Contains(view.Details, detail) {
			t.Fatalf("details lack %q:\n%s", detail, view.Details)
		}
	}
	labels := []string{}
	for _, choice := range view.Choices {
		labels = append(labels, choice.Label+"="+choice.Option)
	}
	if strings.Join(labels, ",") != "Allow=allow,Don't allow=refuse" || view.Default != "refuse" {
		t.Fatalf("choices %v default %q", labels, view.Default)
	}
}

// Activity names a box as the runtime pinned it, and a box subject reads as
// its app wherever a program is titled.
func TestActivityNamesABoxByItsPinnedDisplay(t *testing.T) {
	display := popupBoxDisplay(filepath.Join(t.TempDir(), "site"))
	permission := &askclient.PermissionRequest{Targets: []askclient.PermissionTarget{{Account: "account", Program: "box:opencode", Action: "abstraction.model/lookup", Resource: "hf"}}}
	content := asksapi.AnswerContent{Content: &asksapi.CatalogueContent{Slots: display.Slots(), Permission: permission}}
	content.Answer.ID, content.Answer.Key, content.Answer.Option, content.Answer.Asker = "boxed", asks.FirstUseKey, "allow", display.Name()
	event := answerEvent(content, &programTitler{})
	if event.App != "OpenCode in site" || !strings.HasPrefix(event.What, "OpenCode wants to ") {
		t.Fatalf("activity %+v", event)
	}
	if name := (&programTitler{}).name("box:opencode"); name != "OpenCode" {
		t.Fatalf("box:opencode reads as %q", name)
	}
}
