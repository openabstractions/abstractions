//go:build oa_identitytest

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/identitytest"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// A Connect while the app's package cannot be read answers Unavailable with
// reason package and writes nothing. The next Connect, with the package
// readable, writes the permit under the program's address.
func TestConnectWaitsForAnUnreadPackage(t *testing.T) {
	const full = "Fixture.App_1.0.0.0_x64__2p2nqsd0c76g0"
	self := newSelfRegisteredRun(t)
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(base, "WindowsApps", full)
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	program := identity.NormalizeSubjectProgram(filepath.Join(folder, "manifest-editor.exe"))
	// The first Connect's caller gives up once a read has failed: its
	// time ends while the package is still unread.
	failing := false
	attempt, giveUp := context.WithCancel(t.Context())
	defer giveUp()
	identitytest.New(t, identitytest.Facts{Path: program, Package: full, PackageRoot: folder, PackageDeveloper: true, PackageUnread: func() error {
		if failing {
			giveUp()
			return errors.New("fixture: the package cannot be read now")
		}
		return nil
	}})
	run := &connectRun{unsignedRun: &unsignedRun{selfRegisteredRun: self, program: program,
		subject: rwire.Subject{Account: self.f.answerer.Account, Program: program}, name: "manifest-editor"}}
	run.d.connectPanel = func(program string) bool { return identity.SameSubjectProgram(program, self.f.panel.Program) }
	r := run.f.a.rights
	defaults := grants.RuntimeAccountDefaults()
	for i := range defaults {
		if defaults[i].Name == rights.DefaultRegister {
			defaults[i].AllPrograms = true
		}
	}
	if err := r.policy.ConfigureDefaults(r.owner, defaults, func(s rwire.Subject) bool { return s == run.subject }); err != nil {
		t.Fatal(err)
	}
	manifest := starterManifest(starterRequest(grants.NotificationPostAction, `"account"`))
	manifest.Name = run.application()
	manifest.Title = "Fixture"
	if err := os.WriteFile(run.program, manifestPE(registration.EncodeManifest(manifest), false), 0o600); err != nil {
		t.Fatal(err)
	}
	catalog, err := grants.SelectorPermissionDefinitions(grants.SelectorServices{})
	if err != nil {
		t.Fatal(err)
	}
	r.policy.Definitions = catalog
	gateway := &applicationV3Gateway{directory: run.d, policy: r, report: func(err error) { t.Log(err) }}
	if err := run.d.attachApplicationV3(run.ctx, gateway.decoder); err != nil {
		t.Fatal(err)
	}
	if err := r.policy.RegisterAction(grants.NotificationPostAction); err != nil {
		t.Fatal(err)
	}
	if result := run.expect(run.f.panel, run.application(), run.program, run.pin(t)); result.Outcome != fwire.ApplicationOutcomeApplied {
		t.Fatalf("Setup pin: %+v", result)
	}
	entry := run.registerSelf(t)
	request := applications.ChangeRequest{Application: run.application(), ExpectedRevision: entry.Revision}
	admit := func() error { return nil }

	failing = true
	if result := gateway.connectManifest(attempt, run.f.panel, request, admit); result.Outcome != applications.ConnectOutcomeUnavailable || result.Reason != "package" {
		t.Fatalf("Connect over an unread package: %+v", result)
	}
	file, err := os.Open(program)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	failing = false
	address, ok := identity.ProgramAddress(identity.FactsOfHeldFile(file, program, identity.Code{}, identity.ProofNone))
	if !ok {
		t.Fatal("the program has no address")
	}
	subject := rwire.Subject{Account: r.owner, Program: address}
	if read := r.policy.ReadRule(subject, grants.NotificationPostAction, "account"); read.Outcome != rwire.RuleReadOutcomeUnknown {
		t.Fatalf("the unread Connect wrote %+v", read)
	}
	if result := gateway.connectManifest(run.ctx, run.f.panel, request, admit); result.Outcome != applications.ConnectOutcomeApplied {
		t.Fatalf("the next Connect: %+v", result)
	}
	if read := r.policy.ReadRule(subject, grants.NotificationPostAction, "account"); read.Outcome != rwire.RuleReadOutcomeFound {
		t.Fatalf("the next Connect saved under %q: %+v", address, read)
	}
}
