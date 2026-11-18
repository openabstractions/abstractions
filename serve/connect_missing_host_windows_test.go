//go:build windows

package main

import (
	"bytes"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// A Connect of an app whose declared host program is not installed connects
// the app, writes one log line naming the host, and writes no rule for the
// host.
func TestConnectWithMissingHostConnectsTheApp(t *testing.T) {
	local := t.TempDir()
	t.Setenv("LOCALAPPDATA", local)
	_, _, hostKey := signedRuntimeImageFixture(t)
	hostRel := "Programs/vendor/host.exe"

	self := newSelfRegisteredRun(t)
	program := identity.NormalizeSubjectProgram(filepath.Join(t.TempDir(), "panel-sections.exe"))
	run := &connectRun{unsignedRun: &unsignedRun{selfRegisteredRun: self, program: program,
		subject: rwire.Subject{Account: self.f.answerer.Account, Program: program}, name: fixturePanelApp}}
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
	app := starterManifest(starterRequest(grants.NotificationPostAction, `"account"`))
	app.Name, app.Title = fixturePanelApp, "Panel sections"
	app.Offers = appmodel.CommandDeclaration{Version: "appmodel@1", Commands: []appmodel.DeclaredCommand{
		{Name: "host.connect", Class: appmodel.CommandClassEdit}, {Name: "host.add", Class: appmodel.CommandClassEdit}, {Name: "host.suggest", Class: appmodel.CommandClassPropose}}}
	panel := fixturePanelManifest()
	panel.AgentHost = &registration.AgentHost{Program: hostRel, Signer: hostKey}
	if err := os.WriteFile(run.program, namedResourcesPE(true,
		[]string{oasetup.ApplicationManifestResourceName, oasetup.ApplicationPanelResourceName},
		[][]byte{registration.EncodeManifest(app), registration.EncodePanelManifest(panel)}), 0o600); err != nil {
		t.Fatal(err)
	}
	catalog, err := grants.SelectorPermissionDefinitions(grants.SelectorServices{})
	if err != nil {
		t.Fatal(err)
	}
	r.policy.Definitions = catalog
	gateway := &applicationV3Gateway{directory: run.d, policy: r}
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

	var logged bytes.Buffer
	saved := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	t.Cleanup(func() { slog.SetDefault(saved) })

	request := applications.ChangeRequest{Application: run.application(), ExpectedRevision: entry.Revision}
	admit := func() error { return nil }
	if result := gateway.connectManifest(run.ctx, run.f.panel, request, admit); result.Outcome != applications.ConnectOutcomeApplied {
		t.Fatalf("Connect without the host: %+v", result)
	}
	if read := r.policy.ReadRule(run.subject, grants.NotificationPostAction, "account"); read.Outcome != rwire.RuleReadOutcomeFound {
		t.Fatalf("the app's own rule: %+v", read)
	}
	if n := strings.Count(logged.String(), "could not hold the declared host"); n != 1 || !strings.Contains(logged.String(), hostRel) {
		t.Fatalf("%d log lines for the missing host:\n%s", n, logged.String())
	}

}
