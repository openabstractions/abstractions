//go:build windows

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"testing"
	"time"

	legacy "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// TestIntegrationWakeIsTheRuntimesOwnVerb: the example integration registers
// through the real applications@3 registry and schema. A caller's public
// Activate of its wake verb is refused, and a wake declaration the wake
// decision never saw limits the host's tools.
func TestIntegrationWakeIsTheRuntimesOwnVerb(t *testing.T) {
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
	declared, ok := run.d.keptIntegrationWake(run.ctx, exampleIntegrationApp)
	if !ok || !declared.limitsHostTools() {
		t.Fatalf("an undecided wake declaration: %+v %v", declared, ok)
	}
	gateway := &applicationV3Gateway{directory: run.d, policy: run.f.a.rights}
	gateway.load = gateway.loadDeclaration
	caller := applicationV3Caller{subject: rights.Subject{Account: run.d.owner, Program: "codex"}, peer: &identity.Peer{}, recheck: func() error { return nil }}
	got := gateway.activate(run.ctx, caller, "wake-key", applications.ActivateRequest{Application: exampleIntegrationApp, Verb: integrationWakeVerb})
	if got.Outcome != applications.ActivationOutcomeForbidden || got.Reason != "wake" {
		t.Fatalf("public Activate of wake: %+v", got)
	}
}

// TestIntegrationWakeWithoutDeclarationStaysTheRuntimes: an integration
// whose kept Panel manifest declares an agent but no wake still serves the
// wake verb, and a caller's public Activate of it is refused.
func TestIntegrationWakeWithoutDeclarationStaysTheRuntimes(t *testing.T) {
	run, subject, program := newPanelRun(t)
	panelProgram := run.f.panel.Program
	run.d.connectPanel = func(program string) bool { return identity.SameSubjectProgram(program, panelProgram) }
	app, panel := exampleIntegrationDocuments(t)
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(panel, &fields); err != nil {
		t.Fatal(err)
	}
	delete(fields, "wake")
	panel, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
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
	if _, ok := run.d.keptIntegrationWake(run.ctx, exampleIntegrationApp); ok {
		t.Fatal("a Panel manifest without wake has a wake declaration")
	}
	gateway := &applicationV3Gateway{directory: run.d, policy: run.f.a.rights}
	gateway.load = gateway.loadDeclaration
	caller := applicationV3Caller{subject: rights.Subject{Account: run.d.owner, Program: "codex"}, peer: &identity.Peer{}, recheck: func() error { return nil }}
	got := gateway.activate(run.ctx, caller, "wake-key", applications.ActivateRequest{Application: exampleIntegrationApp, Verb: integrationWakeVerb})
	if got.Outcome != applications.ActivationOutcomeForbidden || got.Reason != "wake" {
		t.Fatalf("public Activate of an undeclared integration's wake: %+v", got)
	}
}

// TestIntegrationWakeCommandIsRefusedThroughCall: the applications@3
// registry and schema refuse a manifest that offers a command named wake,
// and a caller's public Call of wake on the registered integration is
// refused.
func TestIntegrationWakeCommandIsRefusedThroughCall(t *testing.T) {
	run, subject, program := newPanelRun(t)
	panelProgram := run.f.panel.Program
	run.d.connectPanel = func(program string) bool { return identity.SameSubjectProgram(program, panelProgram) }
	app, panel := exampleIntegrationDocuments(t)
	register := func(app []byte) legacy.ApplicationOutcome {
		t.Helper()
		if err := os.WriteFile(program, namedResourcesPE(true, []string{oasetup.ApplicationManifestResourceName, oasetup.ApplicationPanelResourceName}, [][]byte{app, panel}), 0o600); err != nil {
			t.Fatal(err)
		}
		pin, _ := imagePin(t, program)
		if out := run.d.expectConnect(run.ctx, run.f.panel, applications.ConnectExpectation{Application: exampleIntegrationApp, Program: program, SHA256: pin}); out.Outcome != legacy.ApplicationOutcomeApplied {
			t.Fatalf("Connect: %+v", out)
		}
		return run.d.registerApplicationV3(run.ctx, subject, fileid.Self, program, "").Outcome
	}
	if out := register(bytes.Replace(app, []byte(`"commands": [`), []byte(`"commands": [{"name": "wake", "class": "commit"},`), 1)); out != legacy.ApplicationOutcomeInvalid {
		t.Fatalf("a manifest offering a wake command registered: %v", out)
	}
	if out := register(app); out != legacy.ApplicationOutcomeApplied {
		t.Fatalf("registration: %v", out)
	}
	gateway := &applicationV3Gateway{directory: run.d, policy: run.f.a.rights, audit: func(context.Context, appmodel.CallRecord, string) error { return nil }}
	gateway.load = gateway.loadDeclaration
	caller := applicationV3Caller{subject: rights.Subject{Account: run.d.owner, Program: "codex"}, peer: &identity.Peer{}, recheck: func() error { return nil }}
	got := gateway.call(run.ctx, caller, "wake-call", appmodel.GatewayCall{Application: exampleIntegrationApp, Tool: integrationWakeVerb, Arguments: appmodel.Raw(`{"context":"c","pointer":"p"}`)}, nil)
	if got.Answer == nil || got.Answer.Result == nil || got.Answer.Result.Reason != "wake" {
		t.Fatalf("public Call of wake: %+v %+v", got, got.Answer)
	}
}

// TestIntegrationWakeStartsItsHostBesideOpenChats: the example integration
// registers through the real applications@3 registry and schema, and an open
// chat runs its own instance of the integration's program, which the runtime
// does not own. A wake still starts the integration's host instance, and a
// public open still refuses beside that unowned instance.
func TestIntegrationWakeStartsItsHostBesideOpenChats(t *testing.T) {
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
	// The open chat's lease outlasts the test: it ends at the test's
	// deadline, or in year 2242 when the test has none.
	due, ok := t.Deadline()
	if !ok {
		due = time.Unix(1<<33, 0)
	}
	run.d.mu.Lock()
	run.d.instances["open-chat"] = applicationLease{application: exampleIntegrationApp, owner: rights.Subject{Account: run.d.owner, Program: program}, session: "desktop",
		value: legacy.ApplicationInstance{Instance: "open-chat", Contexts: []legacy.ApplicationContext{{Name: "chat-open"}}, Interfaces: []legacy.ApplicationInterface{}, ExpiresUnixMs: due.UnixMilli()}, deadline: due}
	run.d.mu.Unlock()
	started := errors.New("host started")
	gateway := &applicationV3Gateway{directory: run.d, policy: run.f.a.rights}
	gateway.load = gateway.loadDeclaration
	gateway.start = func(_ context.Context, image oasetup.OwnedApplicationImage, _ ownedApplicationBinding, _ []string, _ func(context.Context, ownedApplicationBinding) error) (*ownedApplicationSession, error) {
		if image.Close != nil {
			_ = image.Close()
		}
		return nil, started
	}
	if _, _, _, err := gateway.integrationSession(run.ctx, run.d.owner, "desktop", exampleIntegrationApp); !errors.Is(err, started) {
		t.Fatalf("a wake beside an open chat did not start the host: %v", err)
	}
	k, err := gateway.load(run.ctx, nil, exampleIntegrationApp)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := gateway.beginOwnedApplicationAs(run.ctx, run.d.owner, func() (string, bool) { return "desktop", true }, k, ""); err == nil || err.Error() != "owned_host" {
		t.Fatalf("a public open beside an unowned instance: %v", err)
	}
}
