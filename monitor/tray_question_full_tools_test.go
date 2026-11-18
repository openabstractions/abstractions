package main

import (
	asksapi "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"

	"path/filepath"
	"strings"
	"testing"

	askclient "github.com/openabstractions/abstraction-asks/go/client"
	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/grants"
)

// The full-tools question comes from the sending app: its window and
// requester name Claude, the heading asks whether Claude may give OpenCode
// work, and the sender's chat stands in the details only.
func TestFullToolsQuestionNamesTheChat(t *testing.T) {
	root := t.TempDir()
	previous := agentConnectorRoot
	agentConnectorRoot = func() string { return root }
	t.Cleanup(func() { agentConnectorRoot = previous })
	receiver := filepath.Join(root, "oa-opencode-integration"+oaProgramSuffix)
	saved := oaSameSigner
	oaSameSigner = func(program string) bool { return program == receiver }
	t.Cleanup(func() { oaSameSigner = saved })
	resource := grants.MessageFullToolsChatResource("oa-claude-integration", "chat-1")
	permission := &askclient.PermissionRequest{Targets: []askclient.PermissionTarget{{Account: "account", Program: receiver, Action: grants.ApplicationMessageFullToolsAction, Resource: resource}}}
	names := newProgramTitler([]fwire.ApplicationEntry{
		{Scope: fwire.ScopeLocal, Descriptor: fwire.ApplicationDescriptor{Name: "oa-opencode-integration", Title: "OpenCode", Program: receiver}},
		{Scope: fwire.ScopeLocal, Descriptor: fwire.ApplicationDescriptor{Name: "oa-claude-integration", Title: "Claude", Program: `C:\apps\oa-claude-integration.exe`}},
	})
	record := firstUseFixture("full-tools", receiver, grants.ApplicationMessageFullToolsAction, resource)
	for _, c := range []struct{ title, body, from string }{
		{"Release 0.9.1", "OpenCode can then read and change files and run commands for Claude's tasks, also while you are away. You can turn this off in OpenAbstractions.", "Tasks from: Claude, chat “Release 0.9.1”"},
		{"", "OpenCode can then read and change files and run commands for Claude's tasks, also while you are away. You can turn this off in OpenAbstractions.", "Tasks from: Claude, one of its chats"},
	} {
		slots := map[string]string{"chat.sender": "Claude"}
		if c.title != "" {
			slots["chat.title"] = c.title
		}
		view := trayQuestionViewForContent(record, trayPublisher{}.forPrompt(names), permission, "", &asksapi.CatalogueContent{Slots: slots, Permission: permission})
		if view.Permission == nil || view.Instruction != "Let Claude give OpenCode work?" || view.Permission.Requester != "Claude" || view.Title != "Claude" {
			t.Fatalf("heading %q requester %+v", view.Instruction, view.Permission)
		}
		if !strings.Contains(view.Permission.Scope, c.body) || !strings.Contains(view.Details, c.from) {
			t.Fatalf("body %q details %q", view.Permission.Scope, view.Details)
		}
		var buttons []string
		for _, choice := range view.Choices {
			buttons = append(buttons, choice.Label)
		}
		t.Logf("requester: %s\nheading: %s\nbody: %s\nbuttons: %s\ndetails:\n%s", view.Permission.Requester, view.Instruction, view.Content, strings.Join(buttons, " | "), view.Details)
	}
}
