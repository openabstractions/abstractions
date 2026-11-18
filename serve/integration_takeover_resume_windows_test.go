//go:build windows

package main

import (
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// A pass that moved the rules and stopped before the registration is
// finished by the next pass: the registration moves to the installed copy.
func TestInstalledIntegrationTakeoverResumesTheRegistration(t *testing.T) {
	run, root := newIntegrationRun(t)
	run.wireNamePending(t)
	run.d.takeOverName = run.f.a.rights.takeOverName
	policy := run.f.a.rights.policy
	old := run.subject
	if err := policy.Set(old, grants.ApplicationReceiveAction, "app:comfyui", true); err != nil {
		t.Fatal(err)
	}
	run.register(t)

	folder := filepath.Join(root, "comfyui")
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	installed := filepath.Join(folder, "comfyui.exe")
	writeUnsignedImage(t, installed, "ComfyUI", true)
	now := rwire.Subject{Account: old.Account, Program: identity.NormalizeSubjectProgram(installed)}
	if _, err := policy.MoveSubjectRules(run.ctx, old, now, rights.RuleEdit{By: run.f.a.rights.self(), Why: installedByAdministratorWhy}, run.ctx.Err); err != nil {
		t.Fatal(err)
	}

	run.discover(t)
	if _, f, ok := run.entry(); !ok || !oasetup.SamePrograms(f.Source.Program, installed) {
		t.Fatalf("the registration stayed with the displaced copy: %v %+v", ok, f.Source)
	}
}
