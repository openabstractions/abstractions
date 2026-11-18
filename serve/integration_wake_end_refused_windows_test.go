//go:build windows

package main

import (
	"bytes"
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

// TestPublicCallAndActivateRefuseWakeEnd: an integration that declares wake
// and offers wake_end registers through the real applications@3 registry and
// schema. A caller's public Call and Activate of wake_end are refused as
// wake is, before any helper is reached.
func TestPublicCallAndActivateRefuseWakeEnd(t *testing.T) {
	run, subject, program := newPanelRun(t)
	panelProgram := run.f.panel.Program
	run.d.connectPanel = func(program string) bool { return identity.SameSubjectProgram(program, panelProgram) }
	app, panel := exampleIntegrationDocuments(t)
	wakeEnd := []byte(`"verbs": [
    {"name": "wake_end", "class": "send", "input_schema": {"type":"object","properties":{"context":{"type":"string"},"pointer":{"type":"string"},"chat":{"type":"object"}},"required":["context","pointer"],"additionalProperties":false}},`)
	app = bytes.Replace(app, []byte(`"verbs": [`), wakeEnd, 1)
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
	payload := `{"context":"c","pointer":"p","chat":{"chat_id":"x"}}`
	if got := gateway.activate(run.ctx, caller, "wake-end-key", applications.ActivateRequest{Application: exampleIntegrationApp, Verb: integrationWakeEndVerb, Payload: applications.Raw(payload)}); got.Outcome != applications.ActivationOutcomeForbidden || got.Reason != "wake" {
		t.Fatalf("public Activate of wake_end: %+v", got)
	}
	got := gateway.call(run.ctx, caller, "wake-end-call", appmodel.GatewayCall{Application: exampleIntegrationApp, Tool: integrationWakeEndVerb, Arguments: appmodel.Raw(payload)}, nil)
	if got.Answer == nil || got.Answer.Result == nil || got.Answer.Result.Reason != "wake" {
		t.Fatalf("public Call of wake_end: %+v %+v", got, got.Answer)
	}
}
