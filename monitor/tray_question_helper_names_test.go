package main

import (
	"path/filepath"
	"strings"
	"testing"

	askclient "github.com/openabstractions/abstraction-asks/go/client"
	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/grants"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
)

// An update leaves the helpers registered under their own names from an
// unsigned preview: the start question names each by the app it belongs to
// and shows that app's icon. A stranger's program keeps its file name, and a
// stranger's file with a helper's file name under another name gets none of
// the helper's words or icon.
func TestUnsignedPreviewHelperQuestionNamesItsApp(t *testing.T) {
	dir := t.TempDir()
	// The installed place, Program Files\OpenAbstractions\integrations,
	// leaves writes to administrators and the system; an unsigned helper
	// there, without Developer Mode, reads as its app.
	installed := filepath.Join(dir, "Program Files", "OpenAbstractions", "integrations")
	savedMode, savedOwned := oaDeveloperMode, oaMachineOwned
	oaDeveloperMode = func() bool { return false }
	oaMachineOwned = func(path string) bool { return strings.HasPrefix(path, installed+string(filepath.Separator)) }
	t.Cleanup(func() { oaDeveloperMode, oaMachineOwned = savedMode, savedOwned })
	opencodeHelper := filepath.Join(installed, "oa-opencode-integration", integrations.HelperProgramHere("oa-opencode-integration"))
	claudeHelper := filepath.Join(installed, "oa-claude-integration", integrations.HelperProgramHere("oa-claude-integration"))
	opencode := filepath.Join(dir, "OpenCode", "opencode.exe")
	resource := "app:oa-claude-integration/start:" + strings.Repeat("c", 64)
	entries := []fwire.ApplicationEntry{
		{Scope: fwire.ScopeLocal, Descriptor: fwire.ApplicationDescriptor{Name: "oa-opencode-integration", Title: "OpenCode integration", Program: opencodeHelper}},
		{Scope: fwire.ScopeLocal, Descriptor: fwire.ApplicationDescriptor{Name: "oa-claude-integration", Title: "Claude integration", Program: claudeHelper}},
		{Scope: fwire.ScopeLocal, Descriptor: fwire.ApplicationDescriptor{Name: "opencode", Title: "OpenCode", Program: opencode}},
	}
	ask := func(sender string, entries []fwire.ApplicationEntry) trayQuestionPresentation {
		record := firstUseFixture("helper-start", sender, grants.ApplicationMessageStartAction, resource)
		permission := &askclient.PermissionRequest{Targets: []askclient.PermissionTarget{{Account: "account", Program: sender, Action: grants.ApplicationMessageStartAction, Resource: resource}}}
		return trayQuestionViewForPermission(record, trayPublisher{}.forPrompt(newProgramTitler(entries)), permission)
	}

	view := ask(opencodeHelper, entries)
	if view.Instruction != "Allow OpenCode to give Claude tasks in your Claude chats?" || view.Permission.Requester != "OpenCode" {
		t.Fatalf("heading %q requester %q", view.Instruction, view.Permission.Requester)
	}
	if view.Permission.Scope != "Claude works on them with its own access, also while you're away." {
		t.Fatalf("body %q", view.Permission.Scope)
	}
	if view.Permission.RequesterProgram != opencode {
		t.Fatalf("icon %q, want the app's own %q", view.Permission.RequesterProgram, opencode)
	}

	// Without the app registered, the helper keeps today's icon.
	if view := ask(opencodeHelper, entries[:2]); view.Permission.RequesterProgram != opencodeHelper || view.Permission.Requester != "OpenCode" {
		t.Fatalf("icon %q requester %q", view.Permission.RequesterProgram, view.Permission.Requester)
	}

	// A stranger's program, and a stranger's file named as a helper under its
	// own registered name, keep their own names and icons.
	stranger := filepath.Join(dir, "elsewhere", "oa-opencode-integration"+oaProgramSuffix)
	strangers := append(entries[1:], fwire.ApplicationEntry{Scope: fwire.ScopeLocal, Descriptor: fwire.ApplicationDescriptor{Name: "lookalike", Title: "OpenAbstractions for OpenCode", Program: stranger}})
	view = ask(stranger, strangers)
	if view.Permission.Requester != "lookalike" || view.Permission.RequesterProgram != stranger {
		t.Fatalf("stranger reads %q with icon %q", view.Permission.Requester, view.Permission.RequesterProgram)
	}
	// An entry an earlier version stored under the helper's name, whose
	// program is a copy in a folder the account writes, reads as that file:
	// its own name and icon in the title and the question.
	copied := filepath.Join(dir, "AppData", "oa-opencode-integration"+oaProgramSuffix)
	stored := append([]fwire.ApplicationEntry{{Scope: fwire.ScopeLocal, Descriptor: fwire.ApplicationDescriptor{Name: "oa-opencode-integration", Title: "OpenAbstractions for OpenCode", Program: copied}}}, entries[1:]...)
	view = ask(copied, stored)
	if view.Permission.Requester != "oa-opencode-integration" || view.Permission.RequesterProgram != copied || strings.Contains(view.Instruction, "OpenCode to") {
		t.Fatalf("a copy in an account folder reads %q, %q with icon %q", view.Instruction, view.Permission.Requester, view.Permission.RequesterProgram)
	}
	if title, _ := newProgramTitler(stored).title(copied); !strings.HasPrefix(title, "oa-opencode-integration") {
		t.Fatalf("a copy in an account folder is titled %q", title)
	}
	if title, _ := newProgramTitler(entries).title(opencodeHelper); title != "OpenCode" {
		t.Fatalf("the installed helper is titled %q", title)
	}
	plain := filepath.Join(dir, "tools", "tool.exe")
	if view := ask(plain, entries); view.Permission.Requester != "tool" {
		t.Fatalf("unregistered program reads %q", view.Permission.Requester)
	}
}

// The app that runs a helper is named as its own registration gives it, from
// its manifest; the catalogue's name stands while the app is not registered.
func TestAHelperReadsAsItsAppsOwnTitle(t *testing.T) {
	dir := t.TempDir()
	installed := filepath.Join(dir, "Program Files", "OpenAbstractions", "integrations")
	savedMode, savedOwned := oaDeveloperMode, oaMachineOwned
	oaDeveloperMode = func() bool { return false }
	oaMachineOwned = func(path string) bool { return strings.HasPrefix(path, installed+string(filepath.Separator)) }
	t.Cleanup(func() { oaDeveloperMode, oaMachineOwned = savedMode, savedOwned })
	helper := filepath.Join(installed, "oa-opencode-integration", integrations.HelperProgramHere("oa-opencode-integration"))
	entries := []fwire.ApplicationEntry{
		{Scope: fwire.ScopeLocal, Descriptor: fwire.ApplicationDescriptor{Name: "oa-opencode-integration", Title: "OpenCode integration", Program: helper}},
		{Scope: fwire.ScopeLocal, Descriptor: fwire.ApplicationDescriptor{Name: "opencode", Title: "OpenCode Desktop", Program: filepath.Join(dir, "OpenCode", "opencode.exe")}},
	}
	desktop := entries[1].Descriptor.Program
	savedPublisher := sourcePublisher
	trusted := true
	sourcePublisher = func(program string) string {
		if program == desktop && trusted {
			return "OpenCode Labs"
		}
		return "Unknown publisher"
	}
	t.Cleanup(func() { sourcePublisher = savedPublisher })
	if title, _ := newProgramTitler(entries).title(helper); title != "OpenCode Desktop" {
		t.Fatalf("the helper of a registered app is titled %q", title)
	}
	if title, _ := newProgramTitler(entries[:1]).title(helper); title != "OpenCode" {
		t.Fatalf("the helper of an app not registered is titled %q", title)
	}
	// A stored registration of the app's name whose image has no trusted
	// signature gives no title.
	trusted = false
	if title, _ := newProgramTitler(entries).title(helper); title != "OpenCode" {
		t.Fatalf("an untrusted registration of the app's name titles the helper %q", title)
	}
}
