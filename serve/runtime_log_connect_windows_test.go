package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/grants"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	logservice "github.com/openabstractions/abstraction-logging/go/service"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// The person's Connect writes the agent's manifest request to read the
// runtime's records, and the runtime's own decision then admits that agent
// and no other program. The person's block refuses it again.
func TestAgentReadsRuntimePopupsNewestFirst(t *testing.T) {
	self := newSelfRegisteredRun(t)
	program := identity.NormalizeSubjectProgram(filepath.Join(t.TempDir(), "agent-integration.exe"))
	run := &connectRun{unsignedRun: &unsignedRun{selfRegisteredRun: self, program: program,
		subject: rwire.Subject{Account: self.f.answerer.Account, Program: program}, name: "agent-integration"}}
	run.d.connectPanel = func(program string) bool { return identity.SameSubjectProgram(program, self.f.panel.Program) }
	r := run.f.a.rights
	manifest := starterManifest(starterRequest(host.LogHistoryAction, `"`+host.RuntimeLogResource+`"`))
	manifest.Name, manifest.Title = run.application(), "Agent"
	if err := os.WriteFile(run.program, manifestPE(registration.EncodeManifest(manifest), false), 0o600); err != nil {
		t.Fatal(err)
	}
	catalog, err := grants.SelectorPermissionDefinitions(grants.SelectorServices{})
	if err != nil {
		t.Fatal(err)
	}
	r.policy.Definitions = catalog
	if err := r.policy.RegisterAction(host.LogHistoryAction); err != nil {
		t.Fatal(err)
	}
	gateway := &applicationV3Gateway{directory: run.d, policy: r}
	if err := run.d.attachApplicationV3(run.ctx, gateway.decoder); err != nil {
		t.Fatal(err)
	}
	if result := run.expect(run.f.panel, run.application(), run.program, run.pin(t)); result.Outcome != fwire.ApplicationOutcomeApplied {
		t.Fatalf("Setup pin: %+v", result)
	}
	entry := run.registerSelf(t)
	decide := host.RuntimeLogReadFromRights(r.decider())
	other := rwire.Subject{Account: run.subject.Account, Program: identity.NormalizeSubjectProgram(filepath.Join(t.TempDir(), "other.exe"))}
	if err := decide(run.ctx, run.subject); err == nil {
		t.Fatal("an unconnected agent read the runtime's records")
	}
	request := applications.ChangeRequest{Application: run.application(), ExpectedRevision: entry.Revision}
	if result := gateway.connectManifest(run.ctx, run.f.panel, request, func() error { return nil }); result.Outcome != applications.ConnectOutcomeApplied {
		t.Fatalf("Connect: %+v", result)
	}
	if err := decide(run.ctx, run.subject); err != nil {
		t.Fatalf("the Connected agent was refused: %v", err)
	}
	if err := decide(run.ctx, other); err == nil || errors.Is(err, logservice.ErrHistoryPolicyUnavailable) {
		t.Fatalf("a program Connect did not name read %v", err)
	}
}

// The person's block on the agent's whole log history also refuses the
// runtime's records that Connect granted, and Undo of the Connect removes
// the rule it wrote.
func TestHistoryBlockRefusesConnectedRuntimeReads(t *testing.T) {
	self := newSelfRegisteredRun(t)
	program := identity.NormalizeSubjectProgram(filepath.Join(t.TempDir(), "agent-integration.exe"))
	run := &connectRun{unsignedRun: &unsignedRun{selfRegisteredRun: self, program: program,
		subject: rwire.Subject{Account: self.f.answerer.Account, Program: program}, name: "agent-integration"}}
	run.d.connectPanel = func(program string) bool { return identity.SameSubjectProgram(program, self.f.panel.Program) }
	r := run.f.a.rights
	manifest := starterManifest(starterRequest(host.LogHistoryAction, `"`+host.RuntimeLogResource+`"`))
	manifest.Name, manifest.Title = run.application(), "Agent"
	if err := os.WriteFile(run.program, manifestPE(registration.EncodeManifest(manifest), false), 0o600); err != nil {
		t.Fatal(err)
	}
	catalog, err := grants.SelectorPermissionDefinitions(grants.SelectorServices{})
	if err != nil {
		t.Fatal(err)
	}
	r.policy.Definitions = catalog
	if err := r.policy.RegisterAction(host.LogHistoryAction); err != nil {
		t.Fatal(err)
	}
	gateway := &applicationV3Gateway{directory: run.d, policy: r}
	if err := run.d.attachApplicationV3(run.ctx, gateway.decoder); err != nil {
		t.Fatal(err)
	}
	if result := run.expect(run.f.panel, run.application(), run.program, run.pin(t)); result.Outcome != fwire.ApplicationOutcomeApplied {
		t.Fatalf("Setup pin: %+v", result)
	}
	entry := run.registerSelf(t)
	decide := host.RuntimeLogReadFromRights(r.decider())
	admit := func() error { return nil }
	request := applications.ChangeRequest{Application: run.application(), ExpectedRevision: entry.Revision}
	if result := gateway.connectManifest(run.ctx, run.f.panel, request, admit); result.Outcome != applications.ConnectOutcomeApplied {
		t.Fatalf("Connect: %+v", result)
	}
	if err := decide(run.ctx, run.subject); err != nil {
		t.Fatalf("the Connected agent was refused: %v", err)
	}
	if err := r.policy.Set(run.subject, host.LogHistoryAction, host.LogHistoryResource, false); err != nil {
		t.Fatal(err)
	}
	if err := decide(run.ctx, run.subject); !errors.Is(err, logservice.ErrRuntimeLogBlocked) {
		t.Fatalf("a block on the agent's whole history left the runtime's records readable: %v", err)
	}
	removed, err := r.policy.RemoveConnectRules(run.ctx, run.application(), standingReceipt(t, r, run.application()), r.self(), admit)
	if err != nil || len(removed) != 1 || removed[0].Resource != host.RuntimeLogResource {
		t.Fatalf("Undo: %+v, %v", removed, err)
	}
	if read := r.policy.ReadRule(run.subject, host.LogHistoryAction, host.RuntimeLogResource); read.Outcome != rwire.RuleReadOutcomeUnknown {
		t.Fatalf("the Connect rule outlived its Undo: %+v", read)
	}
	if read := r.policy.ReadRule(run.subject, host.LogHistoryAction, host.LogHistoryResource); read.Outcome != rwire.RuleReadOutcomeFound {
		t.Fatalf("Undo removed the person's block: %+v", read)
	}
}
