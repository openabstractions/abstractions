//go:build linux

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"strings"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// An update of an app with an administrator's entry keeps every permission
// the person gave: the administrator's Connect of the new image moves the
// pin, and the person's extra permit and Never stay.
func TestAdminConnectOfAnUpdateKeepsThePersonsPermissions(t *testing.T) {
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

	extra, never := "abstraction.test/extra", "abstraction.test/never"
	for _, action := range []string{extra, never} {
		if err := r.policy.RegisterAction(action); err != nil {
			t.Fatal(err)
		}
	}
	if out := run.d.registerApplicationV3(run.ctx, subject, fileid.Self, program, ""); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("the app's own registration: %+v", out)
	}
	select {
	case <-applied:
	case <-t.Context().Done():
		t.Fatal("the administrator's Connect never ran")
	}
	// The person allows one more thing and says Never to another.
	rules := []rwire.PolicyRule{
		{Subject: subject, Action: extra, Resource: "account", Permit: true},
		{Subject: subject, Action: never, Resource: "account", Permit: false},
	}
	if _, err := r.policy.EnsureRules(t.Context(), rules, rights.RuleEdit{By: r.self(), Why: "asked at first use"}, t.Context().Err); err != nil {
		t.Fatal(err)
	}

	// The harness registers without the app's process: its rights read the
	// file at the path as an unsigned image. The app's own process on Linux
	// stands at any image of its path (rights ImageStanding), so its
	// registration of the update is allowed here as there.
	decide := run.d.decide
	run.d.decide = func(ctx context.Context, s rwire.Subject, action, resource string) (bool, error) {
		if s == subject && action == ActionApplicationRegisterSelf {
			return true, nil
		}
		return decide(ctx, s, action, resource)
	}
	update, err := os.ReadFile("/usr/bin/false")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(program+".new", update, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(program+".new", program); err != nil {
		t.Fatal(err)
	}
	if out := run.d.registerApplicationV3(run.ctx, subject, fileid.Self, program, ""); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("the update's registration: %+v", out)
	}
	select {
	case <-applied:
	case <-t.Context().Done():
		t.Fatal("the administrator's Connect of the update never ran")
	}
	sum := sha256.Sum256(update)
	if pin := r.policy.PinOf(run.ctx, subject); !strings.EqualFold(pin.Digest, hex.EncodeToString(sum[:])) {
		t.Fatalf("the pin stayed at %q", pin.Digest)
	}
	for _, want := range rules {
		read := r.policy.ReadRule(subject, want.Action, want.Resource)
		if read.Outcome != rwire.RuleReadOutcomeFound || read.Record == nil || read.Record.Rule.Permit != want.Permit {
			t.Fatalf("after the update the person's rule for %s reads %+v", want.Action, read)
		}
	}
	if read := r.policy.ReadRule(subject, grants.NotificationPostAction, "account"); read.Outcome != rwire.RuleReadOutcomeFound {
		t.Fatalf("the manifest's rule after the update: %+v", read)
	}
}
