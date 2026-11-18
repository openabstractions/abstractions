//go:build windows

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/startprofile"
)

// The installed image's takeover carries the old holder's earlier start
// answers in the edit that moves its rules: the moved program holds the
// answer on the current start resource and asks nothing. While the earlier
// forms cannot be read the takeover waits, and the next pass completes it.
func TestTakeoverCarriesStartAnswersInItsEdit(t *testing.T) {
	run, root := newIntegrationRun(t)
	run.wireNamePending(t)
	run.d.takeOverName = run.f.a.rights.takeOverName
	r := run.f.a.rights
	policy := r.policy
	if err := policy.RegisterAction(grants.ApplicationMessageStartAction); err != nil {
		t.Fatal(err)
	}
	old := run.subject
	if err := policy.Set(old, grants.ApplicationReceiveAction, "app:comfyui", true); err != nil {
		t.Fatal(err)
	}
	earlier, never := messageStartResourceWorded("receiver", "earlier"), messageStartResourceWorded("refused", "earlier")
	if err := policy.Set(old, grants.ApplicationMessageStartAction, earlier, true); err != nil {
		t.Fatal(err)
	}
	if err := policy.Set(old, grants.ApplicationMessageStartAction, never, false); err != nil {
		t.Fatal(err)
	}
	run.register(t)
	unreadable := true
	r.startCarries = func(context.Context, string) ([]rights.RuleCarry, error) {
		if unreadable {
			return nil, errors.New("the earlier forms are unreadable")
		}
		return []rights.RuleCarry{
			{Subject: old, Action: grants.ApplicationMessageStartAction, To: messageStartResource("receiver"), Blocks: []string{earlier}, Permits: []string{earlier}},
			{Subject: old, Action: grants.ApplicationMessageStartAction, To: messageStartResource("refused"), Blocks: []string{never}},
		}, nil
	}
	folder := filepath.Join(root, "comfyui")
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	installed := filepath.Join(folder, "comfyui.exe")
	writeUnsignedImage(t, installed, "ComfyUI", true)
	now := rwire.Subject{Account: old.Account, Program: identity.NormalizeSubjectProgram(installed)}

	run.d.discoverIntegrations(run.ctx)
	if r := policy.ReadRule(old, grants.ApplicationReceiveAction, "app:comfyui"); r.Outcome != rwire.RuleReadOutcomeFound {
		t.Fatalf("the takeover ran without the earlier answers: %+v", r)
	}
	unreadable = false
	run.d.discoverIntegrations(run.ctx)
	if got := policy.ReadRule(now, grants.ApplicationMessageStartAction, messageStartResource("receiver")); got.Record == nil || !got.Record.Rule.Permit {
		t.Fatalf("the permit was not carried: %+v", got)
	}
	if got := policy.ReadRule(now, grants.ApplicationMessageStartAction, messageStartResource("refused")); got.Record == nil || got.Record.Rule.Permit {
		t.Fatalf("the Never allow was not carried: %+v", got)
	}
	if asked := receiveQuestions(run.selfRegisteredRun, now.Program, "comfyui"); len(asked) != 0 {
		t.Fatalf("the move asked %d questions", len(asked))
	}
}

// A full takeover pass through discovery, with the production carry, beside
// an enrolled app that has no recipe and one whose approved folder was
// deleted: neither can ever start, so neither holds the takeover, and it
// completes in the first pass.
func TestTakeoverCompletesBesideAppsThatCannotStart(t *testing.T) {
	run, root := newIntegrationRun(t)
	agent1478Attach(t, run.selfRegisteredRun)
	images := t.TempDir()
	gone := t.TempDir()
	profile := startprofile.Profile{Name: "codex-v1", Context: "ctx", Folder: gone, StateDir: gone, CLIFileID: "inert-fixture", Model: "inert-fixture", TimeoutMS: 1000, OutputBytes: 4096, MemoryBytes: 256 << 20, BudgetCents: 1}
	for _, app := range []struct {
		name       string
		activation *wire.ApplicationActivationRecipe
	}{
		{"norecipe", nil},
		{"gone", &wire.ApplicationActivationRecipe{Arguments: profile.Arguments(), Readiness: wire.ApplicationInterface{Name: "messages", Protocol: "mcp", Contract: "fixture/messages@1"}, ReadinessTimeoutMs: 100}},
	} {
		program := filepath.Join(images, app.name+".exe")
		if err := os.WriteFile(program, []byte(app.name), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := run.d.register(run.ctx, run.f.panel, wire.ApplicationDescriptor{Name: app.name, Title: "Fixture agent", Program: program, Activation: app.activation}); got.Outcome != wire.ApplicationOutcomeApplied {
			t.Fatal(app.name, got)
		}
		agent1478Set(t, run.selfRegisteredRun, app.name, "", true)
		answer(t, run.f, agent1478Question(t, run.selfRegisteredRun, app.name).ID, "keep")
		agent1478Wait(t, run.selfRegisteredRun, app.name, "enrolled")
	}
	run.wireNamePending(t)
	r := run.f.a.rights
	run.d.takeOverName = r.takeOverName
	r.startCarries = func(ctx context.Context, name string) ([]rights.RuleCarry, error) {
		return run.d.startCarries(ctx, r, name)
	}
	run.d.messageStartProfile = messageStartProfileResolver(func(context.Context, wire.ApplicationDescriptor, startprofile.Profile) error { return nil })
	policy := r.policy
	if err := policy.RegisterAction(grants.ApplicationMessageStartAction); err != nil {
		t.Fatal(err)
	}
	old := run.subject
	if err := policy.Set(old, grants.ApplicationReceiveAction, "app:comfyui", true); err != nil {
		t.Fatal(err)
	}
	run.register(t)
	if err := os.RemoveAll(gone); err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(root, "comfyui")
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	installed := filepath.Join(folder, "comfyui.exe")
	writeUnsignedImage(t, installed, "ComfyUI", true)
	now := rwire.Subject{Account: old.Account, Program: identity.NormalizeSubjectProgram(installed)}

	run.d.discoverIntegrations(run.ctx)
	if got := policy.ReadRule(now, grants.ApplicationReceiveAction, "app:comfyui"); got.Record == nil || !got.Record.Rule.Permit {
		t.Fatalf("the takeover did not complete in the first pass: %+v", got)
	}
	if got := policy.ReadRule(old, grants.ApplicationReceiveAction, "app:comfyui"); got.Outcome == rwire.RuleReadOutcomeFound {
		t.Fatalf("the old holder still holds the name: %+v", got)
	}
}
