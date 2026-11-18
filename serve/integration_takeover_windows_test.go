//go:build windows

package main

import (
	"context"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// The owner's case: an old per-user copy holds the name, a permit, a block
// and the registration. The installed copy in the administrator's folder
// takes all of them over with no question, and the old copy is refused the
// name afterwards.
func TestInstalledIntegrationTakesOverTheNameAndRules(t *testing.T) {
	run, root := newIntegrationRun(t)
	run.wireNamePending(t)
	run.d.takeOverName = run.f.a.rights.takeOverName
	policy := run.f.a.rights.policy
	old := run.subject
	if err := policy.Set(old, grants.ApplicationReceiveAction, "app:comfyui", true); err != nil {
		t.Fatal(err)
	}
	if err := policy.Set(old, grants.ApplicationReceiveAction, "app:blocked", false); err != nil {
		t.Fatal(err)
	}
	run.register(t)
	oldProgram := run.program

	folder := filepath.Join(root, "comfyui")
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	installed := filepath.Join(folder, "comfyui.exe")
	writeUnsignedImage(t, installed, "ComfyUI", true)
	run.discover(t)

	_, f, ok := run.entry()
	if !ok || !oasetup.SamePrograms(f.Source.Program, installed) {
		t.Fatalf("the registration did not move to the installed copy: %v %+v", ok, f.Source)
	}
	now := rwire.Subject{Account: old.Account, Program: identity.NormalizeSubjectProgram(installed)}
	holder, held, err := policy.ExclusiveHolder(run.ctx, old.Account, grants.ApplicationReceiveAction, "app:comfyui")
	if err != nil || !held || !identity.SameSubjectProgram(holder.Program, now.Program) {
		t.Fatalf("the name did not move: %+v %v %v", holder, held, err)
	}
	if r := policy.ReadRule(now, grants.ApplicationReceiveAction, "app:blocked"); r.Record == nil || r.Record.Rule.Permit {
		t.Fatalf("the block did not move: %+v", r)
	}
	if r := policy.ReadRule(old, grants.ApplicationReceiveAction, "app:comfyui"); r.Outcome != rwire.RuleReadOutcomeUnknown {
		t.Fatalf("the old copy kept its permit: %+v", r)
	}
	if asked := receiveQuestions(run.selfRegisteredRun, now.Program, "comfyui"); len(asked) != 0 {
		t.Fatalf("the move asked %d questions", len(asked))
	}
	if out := run.d.registerApplicationV3(run.ctx, old, fileid.Self, oldProgram, ""); out.Outcome == wire.ApplicationOutcomeApplied {
		t.Fatalf("the displaced copy registered again: %+v", out)
	}
	if asked := receiveQuestions(run.selfRegisteredRun, old.Program, "comfyui"); len(asked) != 0 {
		t.Fatal("the displaced copy was asked for a held name")
	}
}

// An integrations folder the account can write registers nothing.
func TestIntegrationDiscoveryRefusesAUserWritableMachineFolder(t *testing.T) {
	run, root := newIntegrationRun(t)
	integrationMachineCheck = func(image string) error { return realIntegrationMachineCheck(image) }
	placeIntegration(t, run, root)
	run.discover(t)
	if _, _, ok := run.entry(); ok {
		t.Fatal("an image in a user-writable integrations folder registered")
	}
}

// A name another app holds raises no question; the registration is refused
// with reason name.
func TestNoNameQuestionForAHeldName(t *testing.T) {
	run, _ := newIntegrationRun(t)
	run.wireNamePending(t)
	other := rwire.Subject{Account: run.subject.Account, Program: identity.NormalizeSubjectProgram(filepath.Join(t.TempDir(), "other.exe"))}
	if err := run.f.a.rights.policy.Set(other, grants.ApplicationReceiveAction, "app:comfyui", true); err != nil {
		t.Fatal(err)
	}
	if id := run.f.a.admitFirstUse(context.Background(), run.subject, nil, grants.ApplicationReceiveAction, "app:comfyui"); id != "" {
		t.Fatalf("a question was admitted for a held name: %s", id)
	}
	if out := run.d.registerApplicationV3(run.ctx, run.subject, fileid.Self, run.program, ""); out.Outcome != wire.ApplicationOutcomeForbidden || out.Reason != "name" {
		t.Fatalf("the registration of a held name: %+v", out)
	}
}

// An installed integration with no holder for its name registers with no
// question; a copy outside the folder is still asked.
func TestInstalledIntegrationNeedsNoNameQuestion(t *testing.T) {
	run, root := newIntegrationRun(t)
	run.wireNamePending(t)
	placeIntegration(t, run, root)
	run.discover(t)
	_, f, ok := run.entry()
	if !ok || !oasetup.SamePrograms(f.Source.Program, run.program) {
		t.Fatalf("the installed helper is not registered: %v %+v", ok, f.Source)
	}
	if asked := receiveQuestions(run.selfRegisteredRun, identity.NormalizeSubjectProgram(run.program), "comfyui"); len(asked) != 0 {
		t.Fatalf("the installed helper was asked %d questions", len(asked))
	}
}
