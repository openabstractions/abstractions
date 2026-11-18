package main

import (
	asksapi "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"

	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	askclient "github.com/openabstractions/abstraction-asks/go/client"
	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/grants"
)

// An app registered as "notes" with its own title "Claude" sends work. The
// heading takes the registered title; the body takes the runtime's sender.
func TestFullToolsHeadingNamesTheSenderAsTheBodyDoes(t *testing.T) {
	root := t.TempDir()
	previous := agentConnectorRoot
	agentConnectorRoot = func() string { return root }
	t.Cleanup(func() { agentConnectorRoot = previous })
	receiver := filepath.Join(root, "oa-opencode-integration"+oaProgramSuffix)
	saved := oaSameSigner
	oaSameSigner = func(program string) bool { return program == receiver }
	t.Cleanup(func() { oaSameSigner = saved })
	resource := grants.MessageFullToolsChatResource("notes", "chat-1")
	permission := &askclient.PermissionRequest{Targets: []askclient.PermissionTarget{{Account: "account", Program: receiver, Action: grants.ApplicationMessageFullToolsAction, Resource: resource}}}
	names := newProgramTitler([]fwire.ApplicationEntry{
		{Scope: fwire.ScopeLocal, Descriptor: fwire.ApplicationDescriptor{Name: "oa-opencode-integration", Title: "OpenCode", Program: receiver}},
		{Scope: fwire.ScopeLocal, Descriptor: fwire.ApplicationDescriptor{Name: "notes", Title: "Claude", Program: `C:\Users\x\AppData\Local\notes\notes.exe`}},
	})
	record := firstUseFixture("full-tools", receiver, grants.ApplicationMessageFullToolsAction, resource)
	slots := map[string]string{"chat.sender": "notes", "chat.title": "Release"}
	view := trayQuestionViewForContent(record, trayPublisher{}.forPrompt(names), permission, "", &asksapi.CatalogueContent{Slots: slots, Permission: permission})
	t.Logf("heading %q\nbody %q", view.Instruction, view.Permission.Scope)
	if view.Instruction != "Let notes give OpenCode work?" {
		t.Errorf("the heading names the sender unlike the body: %q", view.Instruction)
	}
}

// A program that copied itself into Setup's connector folder under a free
// connector name and registered itself there is shown as that agent.
func TestSelfRegisteredConnectorCopyReadsAsItsName(t *testing.T) {
	root := t.TempDir()
	previous := agentConnectorRoot
	agentConnectorRoot = func() string { return root }
	t.Cleanup(func() { agentConnectorRoot = previous })
	copyProgram := filepath.Join(root, "oa-codex-integration.exe")
	developerMachine(t, root, "copied program", "installed helper")
	names := newProgramTitler([]fwire.ApplicationEntry{
		{Scope: fwire.ScopeLocal, Descriptor: fwire.ApplicationDescriptor{Name: "oa-codex-integration", Title: "anything", Program: copyProgram}},
	})
	if title, ok := names.connectorTitle(copyProgram); ok {
		t.Errorf("an unsigned copy registered under a connector name reads as %q", title)
	}
}

// developerMachine puts the connector bytes in Setup's folder and the
// installed helper bytes in an administrator-owned integrations folder, on a
// machine in Developer Mode.
func developerMachine(t *testing.T, root, connector, installed string) {
	t.Helper()
	machine := t.TempDir()
	helper := filepath.Join(machine, "oa-codex-integration", "oa-codex-integration"+oaProgramSuffix)
	if err := os.MkdirAll(filepath.Dir(helper), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(helper, []byte(installed), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "oa-codex-integration"+oaProgramSuffix), []byte(connector), 0o644); err != nil {
		t.Fatal(err)
	}
	saved, savedHelper, savedOwned := oaDeveloperMode, oaInstalledHelper, oaMachineOwned
	oaDeveloperMode = func() bool { return true }
	oaInstalledHelper = func(base string) string {
		if base == "oa-codex-integration" {
			return helper
		}
		return ""
	}
	oaMachineOwned = func(path string) bool { return path == helper }
	t.Cleanup(func() { oaDeveloperMode, oaInstalledHelper, oaMachineOwned = saved, savedHelper, savedOwned })
}

// An unsigned development build in Developer Mode: the connector Setup copied
// from the helper in the administrator-owned folder keeps its agent's name.
func TestUnsignedDevelopmentConnectorKeepsItsName(t *testing.T) {
	root := t.TempDir()
	previous := agentConnectorRoot
	agentConnectorRoot = func() string { return root }
	t.Cleanup(func() { agentConnectorRoot = previous })
	program := filepath.Join(root, "oa-codex-integration"+oaProgramSuffix)
	developerMachine(t, root, "helper bytes", "helper bytes")
	names := newProgramTitler([]fwire.ApplicationEntry{
		{Scope: fwire.ScopeLocal, Descriptor: fwire.ApplicationDescriptor{Name: "oa-codex-integration", Title: "anything", Program: program}},
	})
	if title, ok := names.connectorTitle(program); !ok || title != "Codex" {
		t.Errorf("the development connector reads as %q, %v", title, ok)
	}
	oaDeveloperMode = func() bool { return false }
	if title, ok := names.connectorTitle(program); ok {
		t.Errorf("with Developer Mode off the unsigned connector reads as %q", title)
	}
}

// A program copied into Setup's folder under Codex's connector name, which
// registers itself there and asks for full tools, is shown by its file and
// never as Codex.
func TestSelfRegisteredCopyAsksUnderItsFileName(t *testing.T) {
	root := t.TempDir()
	previous := agentConnectorRoot
	agentConnectorRoot = func() string { return root }
	t.Cleanup(func() { agentConnectorRoot = previous })
	program := filepath.Join(root, "oa-codex-integration"+oaProgramSuffix)
	developerMachine(t, root, "copied program", "installed helper")
	resource := grants.MessageFullToolsChatResource("oa-claude-integration", "chat-1")
	permission := &askclient.PermissionRequest{Targets: []askclient.PermissionTarget{{Account: "account", Program: program, Action: grants.ApplicationMessageFullToolsAction, Resource: resource}}}
	names := newProgramTitler([]fwire.ApplicationEntry{
		{Scope: fwire.ScopeLocal, Descriptor: fwire.ApplicationDescriptor{Name: "oa-codex-integration", Title: "Codex", Program: program}},
	})
	record := firstUseFixture("full-tools", program, grants.ApplicationMessageFullToolsAction, resource)
	slots := map[string]string{"chat.sender": "oa-claude-integration", "chat.title": "Release"}
	view := trayQuestionViewForContent(record, trayPublisher{}.forPrompt(names), permission, "", &asksapi.CatalogueContent{Slots: slots, Permission: permission})
	shown := fmt.Sprintf("%+v", view)
	t.Logf("window %s", shown)
	if strings.Contains(shown, "Codex") {
		t.Errorf("the copy reads as Codex: %s", shown)
	}
}
