//go:build windows

package main

import (
	asksapi "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"

	"os"
	"path/filepath"
	"strings"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	askclient "github.com/openabstractions/abstraction-asks/go/client"
	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/grants"
)

// A question from a helper OpenAbstractions signed for an app names that
// app in its window title, and its details still name the publisher that
// signed it: first use, spend, the agent's tools and a typed permission,
// for the helper of each integration.
func TestHelperQuestionWindowNamesItsApp(t *testing.T) {
	root := t.TempDir()
	saved, savedSigner := agentConnectorRoot, oaSameSigner
	agentConnectorRoot = func() string { return root }
	t.Cleanup(func() { agentConnectorRoot, oaSameSigner = saved, savedSigner })
	if len(agentConnectors) == 0 {
		t.Fatal("no integrations")
	}
	helpers := map[string]bool{}
	var entries []fwire.ApplicationEntry
	for _, c := range agentConnectors {
		program := filepath.Join(root, c.name+".exe")
		if err := os.WriteFile(program, []byte("fixture helper"), 0o600); err != nil {
			t.Fatal(err)
		}
		helpers[program] = true
		entries = append(entries, fwire.ApplicationEntry{Scope: fwire.ScopeLocal, Descriptor: fwire.ApplicationDescriptor{Name: c.name, Title: c.title, Program: program}})
	}
	oaSameSigner = func(program string) bool { return helpers[program] }
	names := newProgramTitler(entries)
	publisher := trayPublisher{Subject: "OpenAbstractions", Trusted: true}.forPrompt(names)
	for _, c := range agentConnectors {
		program := filepath.Join(root, c.name+".exe")
		check := func(kind string, view trayQuestionPresentation) {
			t.Helper()
			want := c.title
			if kind == "tools" {
				// The full-tools question comes from the app that gives the work.
				want = "Claude"
			}
			if view.Title != want {
				t.Errorf("%s %s: window title %q, want %q", c.name, kind, view.Title, want)
			}
			if !strings.Contains(view.Details, "Publisher: OpenAbstractions (verified)") {
				t.Errorf("%s %s: the details lost the publisher: %q", c.name, kind, view.Details)
			}
		}
		for kind, target := range map[string][2]string{
			"first use": {"abstraction.inference/complete", "host:llama"},
			"spend":     {"abstraction.credentials/apply", "credential:oa-panel-deepseek"},
			"tools":     {grants.ApplicationMessageFullToolsAction, grants.MessageFullToolsChatResource("oa-claude-integration", "chat-1")},
		} {
			record := firstUseFixture("fu-"+c.name, program, target[0], target[1])
			permission := &askclient.PermissionRequest{Targets: []askclient.PermissionTarget{{Account: "S-1-5-21-1000", Program: program, Action: target[0], Resource: target[1]}}}
			var retained *asksapi.CatalogueContent
			if kind == "tools" {
				retained = &asksapi.CatalogueContent{Slots: map[string]string{"chat.sender": "Claude", "chat.title": "Release notes"}, Permission: permission}
			}
			check(kind, trayQuestionViewForContent(record, publisher, permission, "", retained))
		}
		record, details := typedNativeFixture(t, false, false)
		p, err := grants.ApplicationPermission(details.Effect.Subject, "app:comfyui", "ComfyUI", "read")
		if err != nil {
			t.Fatal(err)
		}
		p.Effect.Subject.Program = program
		details.Effect, details.Display, details.EffectDigest, details.Origin = &p.Effect, &p.Display, asks.PermissionEffectDigest(p.Effect), p.Origin
		details.Question.Question.Publisher = "OpenAbstractions"
		details.Question.Question.PublisherTrusted = true
		check("typed permission", trayTypedPermissionView(record, details, names))
	}
}
