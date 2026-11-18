//go:build windows

package main

import (
	"context"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"testing"

	legacy "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// TestPublicCallRefusesChats: the example integration registers through the
// real applications@3 registry and schema, and a caller's public Call of
// its chats tool answers forbidden, reason chats.
func TestPublicCallRefusesChats(t *testing.T) {
	run, subject, program := newPanelRun(t)
	panelProgram := run.f.panel.Program
	run.d.connectPanel = func(program string) bool { return identity.SameSubjectProgram(program, panelProgram) }
	app, panel := exampleIntegrationDocuments(t)
	if err := os.WriteFile(program, namedResourcesPE(true, []string{oasetup.ApplicationManifestResourceName, oasetup.ApplicationPanelResourceName}, [][]byte{app, panel}), 0o600); err != nil {
		t.Fatal(err)
	}
	pin, _ := imagePin(t, program)
	if out := run.d.expectConnect(run.ctx, run.f.panel, applications.ConnectExpectation{Application: exampleIntegrationApp, Program: program, SHA256: pin}); out.Outcome != legacy.ApplicationOutcomeApplied {
		t.Fatalf("Connect: %+v", out)
	}
	if out := run.d.registerApplicationV3(run.ctx, subject, fileid.Self, program, ""); out.Outcome != legacy.ApplicationOutcomeApplied {
		t.Fatalf("registration: %+v", out)
	}
	gateway := &applicationV3Gateway{directory: run.d, policy: run.f.a.rights, audit: func(context.Context, appmodel.CallRecord, string) error { return nil }}
	gateway.load = gateway.loadDeclaration
	caller := applicationV3Caller{subject: rights.Subject{Account: run.d.owner, Program: "codex"}, peer: &identity.Peer{}, recheck: func() error { return nil }}
	got := gateway.call(run.ctx, caller, "chats-call", appmodel.GatewayCall{Application: exampleIntegrationApp, Tool: integrationChatsTool, Arguments: appmodel.Raw(`{}`)}, nil)
	if got.Answer == nil || got.Answer.Result == nil || got.Answer.Result.Reason != "chats" || got.Answer.Result.Outcome != appmodel.CommandOutcomeForbidden {
		t.Fatalf("public Call of chats: %+v %+v", got, got.Answer)
	}
}
