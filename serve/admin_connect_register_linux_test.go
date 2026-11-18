//go:build linux

package main

import (
	"context"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// An app's own registration, with an administrator's entry naming it, writes
// the manifest's Connect rules pinned to its image and then its name permit.
// An operator's registration of the same program uses up nothing.
func TestAdminConnectRegistrationWritesRulesThenName(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root: the program and the entry must be root's alone")
	}
	root, err := os.MkdirTemp("/root", "oa-admin-connect-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	if err := os.Chmod(root, 0o755); err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(root, "admin-check")
	image, err := os.ReadFile("/usr/bin/true")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(program, image, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := starterManifest(starterRequest(grants.NotificationPostAction, `"account"`))
	manifest.Name, manifest.Title = "admin-check", "Admin check"
	if err := os.WriteFile(program+oasetup.ApplicationManifestBeside, registration.EncodeManifest(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(root, "connect")
	if err := os.Mkdir(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "check.json"), []byte(`{"format":1,"program":"`+program+`"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	prior := adminConnectFolder
	adminConnectFolder = func() string { return folder }
	t.Cleanup(func() { adminConnectFolder = prior })

	run := newSelfRegisteredRun(t)
	r := run.f.a.rights
	catalog, err := grants.SelectorPermissionDefinitions(grants.SelectorServices{})
	if err != nil {
		t.Fatal(err)
	}
	r.policy.Definitions = catalog
	for _, action := range []string{grants.NotificationPostAction, grants.ApplicationReceiveAction} {
		if err := r.policy.RegisterAction(action); err != nil {
			t.Fatal(err)
		}
	}
	defaults := grants.RuntimeAccountDefaults()
	for i := range defaults {
		if defaults[i].Name == rights.DefaultRegister {
			defaults[i].AllPrograms = true
		}
	}
	subject := rwire.Subject{Account: run.f.answerer.Account, Program: identity.NormalizeSubjectProgram(program)}
	if err := r.policy.ConfigureDefaults(r.owner, defaults, func(s rwire.Subject) bool { return s == subject }); err != nil {
		t.Fatal(err)
	}
	gateway := &applicationV3Gateway{directory: run.d, policy: r}
	if err := run.d.attachApplicationV3(run.ctx, gateway.decoder); err != nil {
		t.Fatal(err)
	}
	run.d.receiveGrant = r.receiveGrant
	run.d.connectRules = r
	r.adminConnectAnswer = run.d.adminConnectAnswer
	applied := make(chan struct{}, 1)
	run.d.adminConnectApply = func(ctx context.Context, name, revision, program string) {
		gateway.applyAdminConnect(ctx, r, name, revision, program)
		applied <- struct{}{}
	}

	// An operator's registration names the program and answers nothing.
	panel := rwire.Subject{Account: subject.Account, Program: run.f.panel.Program}
	run.d.registerApplicationV3(run.ctx, panel, fileid.Self, program, "")
	if answered, _ := run.d.adminConnectRecorded(run.ctx, adminConnectAnsweredFile, ""); answered {
		t.Fatal("an operator registration used up the administrator's answer")
	}

	out := run.d.registerApplicationV3(run.ctx, subject, fileid.Self, program, "")
	if out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("the app's own registration: %+v", out)
	}
	select {
	case <-applied:
	case <-t.Context().Done():
		t.Fatal("the administrator's Connect never ran")
	}
	rule := r.policy.ReadRule(subject, grants.NotificationPostAction, "account")
	if rule.Outcome != rwire.RuleReadOutcomeFound {
		t.Fatalf("the manifest's rule: %+v", rule)
	}
	if got := r.decide(run.ctx, subject, grants.ApplicationReceiveAction, "app:admin-check"); got.Outcome != rwire.DecisionOutcomePermitted {
		t.Fatalf("the name permit: %v", got.Outcome)
	}

	// A removal whose entries cannot be read stops before it revokes.
	run.d.operator = func(p string) bool { return identity.SameSubjectProgram(p, run.f.panel.Program) }
	run.d.mu.Lock()
	revision := run.d.v3.entries["admin-check"].Revision
	run.d.mu.Unlock()
	aside := folder + ".aside"
	if err := os.Rename(folder, aside); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(folder, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if out := run.d.changeApplicationV3(run.ctx, run.f.panel, "admin-check", revision, "remove"); out.Outcome == wire.ApplicationOutcomeApplied {
		t.Fatal("a removal went ahead without reading the admin entries")
	}
	if rule := r.policy.ReadRule(subject, grants.NotificationPostAction, "account"); rule.Outcome != rwire.RuleReadOutcomeFound {
		t.Fatalf("a stopped removal revoked the app's rules: %+v", rule)
	}
	if err := os.Remove(folder); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(aside, folder); err != nil {
		t.Fatal(err)
	}
	if out := run.d.changeApplicationV3(run.ctx, run.f.panel, "admin-check", revision, "remove"); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("the removal: %+v", out)
	}
	if _, found := run.d.adminConnectFor(run.ctx, program); found {
		t.Fatal("the removed app's entry still connects it")
	}
}
