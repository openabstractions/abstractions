package main

import (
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
	"github.com/openabstractions/abstraction-resource/go/instrument"
	resourceservice "github.com/openabstractions/abstraction-resource/go/service"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

func TestConnectIsOperatorOnlyAndRevisionGuarded(t *testing.T) {
	self := newSelfRegisteredRun(t)
	program := identity.NormalizeSubjectProgram(filepath.Join(t.TempDir(), "manifest-editor.exe"))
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
	manifest := starterManifest(
		starterRequest(grants.NotificationPostAction, `"account"`),
		starterRequest(grants.JobSubmitAction, `"job:download"`),
		starterRequest("abstraction.asks/question.answer", `"apps"`),
	)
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
	gateway := &applicationV3Gateway{directory: run.d, policy: r}
	if err := run.d.attachApplicationV3(run.ctx, gateway.decoder); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{grants.NotificationPostAction, grants.JobSubmitAction} {
		if err := r.policy.RegisterAction(action); err != nil {
			t.Fatal(err)
		}
	}
	revision, _, err := r.policy.DefaultsSnapshot(run.ctx)
	if err != nil {
		t.Fatal(err)
	}
	admit := func() error { return nil }
	edit, err := r.policy.SetDefault(revision, rights.DefaultDownload, false, run.f.panel, admit)
	if err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatalf("switch: %+v, %v", edit, err)
	}
	if result := run.expect(run.f.panel, run.application(), run.program, run.pin(t)); result.Outcome != fwire.ApplicationOutcomeApplied {
		t.Fatalf("Setup pin: %+v", result)
	}
	entry := run.registerSelf(t)
	app := run.application()
	check := func(action, resource string, want rwire.RuleReadOutcome) {
		t.Helper()
		read := r.policy.ReadRule(run.subject, action, resource)
		if read.Outcome != want {
			t.Fatalf("%s: %+v", action, read)
		}
	}
	check(grants.NotificationPostAction, "account", rwire.RuleReadOutcomeUnknown)
	request := applications.ChangeRequest{Application: app, ExpectedRevision: entry.Revision}
	forbidden, err := (&applicationsOperatorReceiver{}).Connect(request)
	if err != nil || forbidden.Outcome != applications.ConnectOutcomeForbidden {
		t.Fatalf("Connect without Panel = %+v, %v", forbidden, err)
	}
	stale := request
	stale.ExpectedRevision = strings.Repeat("f", 48)
	if result := gateway.connectManifest(run.ctx, run.f.panel, stale, admit); result.Outcome != applications.ConnectOutcomeConflict {
		t.Fatalf("stale Connect: %+v", result)
	}
	if result := gateway.connectManifest(run.ctx, run.f.panel, request, admit); result.Outcome != applications.ConnectOutcomeApplied {
		t.Fatalf("Connect: %+v", result)
	}
	check(grants.NotificationPostAction, "account", rwire.RuleReadOutcomeFound)
	check(grants.JobSubmitAction, "job:download", rwire.RuleReadOutcomeUnknown)
	check("abstraction.asks/question.answer", "apps", rwire.RuleReadOutcomeUnknown)
	if result := gateway.connectManifest(run.ctx, run.f.panel, request, admit); result.Outcome != applications.ConnectOutcomeApplied {
		t.Fatalf("Connect retry: %+v", result)
	}
	removed, err := r.policy.RemoveConnectRules(run.ctx, app, standingReceipt(t, r, app), r.self(), admit)
	if err != nil || len(removed) != 1 || removed[0].Action != grants.NotificationPostAction {
		t.Fatalf("undo: %+v, %v", removed, err)
	}
	check(grants.NotificationPostAction, "account", rwire.RuleReadOutcomeUnknown)
}

func TestUpgradeKeepsForeignCodeAppRights(t *testing.T) {
	run := newSelfRegisteredRun(t)
	r := run.f.a.rights
	defaults := grants.RuntimeAccountDefaults()
	if err := r.policy.ConfigureDefaults(r.owner, defaults, nil); err != nil {
		t.Fatal(err)
	}
	catalog, err := grants.SelectorPermissionDefinitions(grants.SelectorServices{})
	if err != nil {
		t.Fatal(err)
	}
	r.policy.Definitions = catalog
	g := &applicationV3Gateway{directory: run.d, policy: r}
	if err := run.d.attachApplicationV3(run.ctx, g.decoder); err != nil {
		t.Fatal(err)
	}
	requests := []registration.RequestedPermission{
		starterRequest(rights.ActionQuestionAsk, `"account"`),
		starterRequest(grants.NotificationPostAction, `"account"`),
		starterRequest(grants.JobSubmitAction, `"job:download"`),
		starterRequest(grants.RouterInventoryAction, `"abstraction.router/inventory"`),
	}
	for _, action := range []string{rights.ActionQuestionAsk, grants.NotificationPostAction, grants.JobSubmitAction, grants.RouterInventoryAction} {
		if err := r.policy.RegisterAction(action); err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	register := func(name string, requests []registration.RequestedPermission) *unsignedRun {
		t.Helper()
		program := identity.NormalizeSubjectProgram(filepath.Join(dir, name+".exe"))
		m := starterManifest(requests...)
		m.Name, m.Title = name, name
		if err := os.WriteFile(program, manifestPE(registration.EncodeManifest(m), false), 0o600); err != nil {
			t.Fatal(err)
		}
		registered := &unsignedRun{selfRegisteredRun: run, program: program, subject: rwire.Subject{Account: r.owner, Program: program}, name: name}
		(&connectRun{unsignedRun: registered}).registerSelf(t)
		return registered
	}
	earlier := register("previous-helper", requests)
	unconnected := register("unconnected-helper", requests)
	removed := register("removed-helper", requests)
	g.connectUpgrade, err = run.d.connectUpgradeSnapshot(run.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.forgetConnectUpgrade(run.ctx, removed.name); err != nil {
		t.Fatal(err)
	}
	snapshot, err := run.d.connectUpgradeSnapshot(run.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, retained := snapshot[removed.name]; retained {
		t.Fatal("the removal left that name eligible after a restart")
	}
	fresh := register("fresh-helper", requests)
	if err := r.policy.ConfigureDefaults(r.owner, defaults, func(s rwire.Subject) bool {
		return s == earlier.subject || s == unconnected.subject || s == fresh.subject || s == removed.subject
	}); err != nil {
		t.Fatal(err)
	}
	g.migrateConnectDefaults(run.ctx)
	for _, row := range []*unsignedRun{earlier, unconnected, fresh, removed} {
		for _, test := range []struct {
			action, resource string
			historical       bool
		}{
			{rights.ActionQuestionAsk, "account", true},
			{grants.NotificationPostAction, "account", true},
			{grants.JobSubmitAction, "job:download", true},
			{grants.RouterInventoryAction, "abstraction.router/inventory", false},
		} {
			saved := r.policy.ReadRule(row.subject, test.action, test.resource)
			if (row == earlier || row == unconnected) && test.historical {
				if saved.Record == nil || !saved.Record.Rule.Permit || saved.Record.Why != "connect" {
					t.Fatalf("%s %s: expected upgraded grant, got %+v", row.name, test.action, saved)
				}
			} else if saved.Outcome != rwire.RuleReadOutcomeUnknown {
				t.Fatalf("%s %s: migration wrote an ineligible rule: %+v", row.name, test.action, saved)
			}
		}
	}
	if questions := openKeepQuestions(run); len(questions) != 0 {
		t.Fatalf("migration asked the person: %v", questions)
	}
}

// A 0.9.0 ComfyUI install that its account defaults no longer cover keeps
// announce for its own app through its manifest request: after the upgrade
// it declares its server with no question.
func TestUpgradedComfyUIDeclaresWithoutAQuestion(t *testing.T) {
	run := newSelfRegisteredRun(t)
	r := run.f.a.rights
	defaults := grants.RuntimeAccountDefaults()
	if err := r.policy.ConfigureDefaults(r.owner, defaults, nil); err != nil {
		t.Fatal(err)
	}
	catalog, err := grants.SelectorPermissionDefinitions(grants.SelectorServices{})
	if err != nil {
		t.Fatal(err)
	}
	r.policy.Definitions = catalog
	g := &applicationV3Gateway{directory: run.d, policy: r}
	if err := run.d.attachApplicationV3(run.ctx, g.decoder); err != nil {
		t.Fatal(err)
	}
	if err := r.policy.RegisterAction(ActionApplicationAnnounce); err != nil {
		t.Fatal(err)
	}
	program := identity.NormalizeSubjectProgram(filepath.Join(t.TempDir(), "comfyui.exe"))
	m := starterManifest(starterRequest(ActionApplicationAnnounce, `"app:comfyui"`))
	m.Name, m.Title = "comfyui", "ComfyUI"
	if err := os.WriteFile(program, manifestPE(registration.EncodeManifest(m), false), 0o600); err != nil {
		t.Fatal(err)
	}
	comfy := &unsignedRun{selfRegisteredRun: run, program: program, subject: rwire.Subject{Account: r.owner, Program: program}, name: "comfyui"}
	(&connectRun{unsignedRun: comfy}).registerSelf(t)
	g.connectUpgrade, err = run.d.connectUpgradeSnapshot(run.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.policy.ConfigureDefaults(r.owner, defaults, func(s rwire.Subject) bool { return s == comfy.subject }); err != nil {
		t.Fatal(err)
	}
	g.migrateConnectDefaults(run.ctx)
	if out := run.d.authorized(run.ctx, comfy.subject, ActionApplicationAnnounce, "app:comfyui"); out != fwire.ApplicationOutcomeApplied {
		t.Fatalf("the upgraded ComfyUI may not declare its server: %v", out)
	}
	if questions := openKeepQuestions(run); len(questions) != 0 {
		t.Fatalf("the upgrade asked the person: %v", questions)
	}
}

func TestRemoveDropsConnectRules(t *testing.T) {
	run := newConnectRun(t)
	reg := run.registerSelf(t)
	r := run.f.a.rights
	run.d.connectRules = r
	const resource = "abstraction.router/inventory"
	if err := r.policy.RegisterAction(grants.RouterInventoryAction); err != nil {
		t.Fatal(err)
	}
	rule := rwire.PolicyRule{Subject: run.subject, Action: grants.RouterInventoryAction, Resource: resource, Permit: true}
	sha, size := imagePin(t, run.program)
	admit := func() error { return nil }
	added, err := r.policy.WriteConnectRules(run.ctx, run.application(), reg.Revision, []rwire.PolicyRule{rule},
		[]rights.ConnectProgram{{Path: run.program, SHA256: sha, Size: size}}, r.self(), false, admit, nil)
	if err != nil || len(added) != 1 {
		t.Fatalf("Connect rules: %v, %v", added, err)
	}
	if err := r.policy.Set(run.subject, ActionApplicationManage, "account", false); err != nil {
		t.Fatal(err)
	}
	removed := run.d.changeApplicationV3(run.ctx, run.f.panel, run.application(), reg.Revision, "remove")
	if removed.Outcome != fwire.ApplicationOutcomeApplied {
		t.Fatalf("remove: %+v", removed)
	}
	if read := r.policy.ReadRule(run.subject, rule.Action, rule.Resource); read.Outcome != rwire.RuleReadOutcomeUnknown {
		t.Fatalf("the Connect permission survived removal: %+v", read)
	}
	if read := r.policy.ReadRule(run.subject, ActionApplicationManage, "account"); read.Record == nil || read.Record.Rule.Permit {
		t.Fatalf("the person's Block changed: %+v", read)
	}
}

// Connect writes a request for a routine command class on another app as the
// requesting app's own rule and leaves a destroy-class request to first use.
// The other app's starter-only command still refuses a caller that holds the
// class rule but did not start it.
func TestConnectWritesCommandRequestOnAnotherApp(t *testing.T) {
	self := newSelfRegisteredRun(t)
	program := identity.NormalizeSubjectProgram(filepath.Join(t.TempDir(), "comfy-reader.exe"))
	run := &connectRun{unsignedRun: &unsignedRun{selfRegisteredRun: self, program: program,
		subject: rwire.Subject{Account: self.f.answerer.Account, Program: program}, name: "comfy-reader"}}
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
	const readAction, destroyAction = "abstraction.facade/command.read", "abstraction.facade/command.destroy"
	manifest := starterManifest(
		starterRequest(readAction, `"app:comfyui"`),
		starterRequest(destroyAction, `"app:comfyui"`),
	)
	manifest.Name = run.application()
	manifest.Title = "Comfy reader"
	if err := os.WriteFile(run.program, manifestPE(registration.EncodeManifest(manifest), false), 0o600); err != nil {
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
	for _, action := range []string{readAction, destroyAction} {
		if err := r.policy.RegisterAction(action); err != nil {
			t.Fatal(err)
		}
	}
	admit := func() error { return nil }
	if result := run.expect(run.f.panel, run.application(), run.program, run.pin(t)); result.Outcome != fwire.ApplicationOutcomeApplied {
		t.Fatalf("Setup pin: %+v", result)
	}
	entry := run.registerSelf(t)
	request := applications.ChangeRequest{Application: run.application(), ExpectedRevision: entry.Revision}
	if result := gateway.connectManifest(run.ctx, run.f.panel, request, admit); result.Outcome != applications.ConnectOutcomeApplied {
		t.Fatalf("Connect: %+v", result)
	}
	if read := r.policy.ReadRule(run.subject, readAction, "app:comfyui"); read.Outcome != rwire.RuleReadOutcomeFound || !read.Record.Rule.Permit {
		t.Fatalf("the read request on another app was not written: %+v", read)
	}
	if read := r.policy.ReadRule(run.subject, destroyAction, "app:comfyui"); read.Outcome != rwire.RuleReadOutcomeUnknown {
		t.Fatalf("Connect wrote a destroy-class command right: %+v", read)
	}

	f, _ := starterFixture(t, true, true)
	f.startedBy(`C:\Agents\other-agent.exe`)
	if outcome, reason := f.end(t, 190); outcome != appmodel.CommandOutcomeNotPermitted || reason != "start_receipt" || f.effects.Load() != 0 {
		t.Fatalf("a class rule reached a starter-only command: %s %s, delivered %d", outcome, reason, f.effects.Load())
	}
}

// An install-folder integration's registration writes no manifest request:
// a never-connected one gets no hold, and a hold the person removed after
// Connect stays removed when its helper registers again.
func TestInstalledIntegrationRegistrationWritesNoHolds(t *testing.T) {
	for _, connected := range []bool{false, true} {
		t.Run(map[bool]string{false: "never connected", true: "removed after Connect"}[connected], func(t *testing.T) {
			self := newSelfRegisteredRun(t)
			program := identity.NormalizeSubjectProgram(filepath.Join(t.TempDir(), "comfy-holder.exe"))
			run := &connectRun{unsignedRun: &unsignedRun{selfRegisteredRun: self, program: program,
				subject: rwire.Subject{Account: self.f.answerer.Account, Program: program}, name: "comfy-holder"}}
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
			manifest := starterManifest(
				starterRequest(resourceservice.ActionHold, `"`+instrument.Card0+`"`),
				starterRequest(resourceservice.ActionHold, `"`+instrument.Memory+`"`),
			)
			manifest.Name = run.application()
			manifest.Title = "Comfy holder"
			if err := os.WriteFile(run.program, manifestPE(registration.EncodeManifest(manifest), false), 0o600); err != nil {
				t.Fatal(err)
			}
			catalog, err := grants.SelectorPermissionDefinitions(grants.SelectorServices{})
			if err != nil {
				t.Fatal(err)
			}
			r.policy.Definitions = catalog
			if err := r.policy.RegisterAction(resourceservice.ActionHold); err != nil {
				t.Fatal(err)
			}
			gateway := &applicationV3Gateway{directory: run.d, policy: r}
			if err := run.d.attachApplicationV3(run.ctx, gateway.decoder); err != nil {
				t.Fatal(err)
			}
			register := func() {
				t.Helper()
				run.registerSelf(t)
				gateway.registered(run.ctx)
			}
			register()
			if connected {
				entry, _, _ := run.entry()
				if result := gateway.connectManifest(run.ctx, run.f.panel, applications.ChangeRequest{Application: run.application(), ExpectedRevision: entry.Revision}, func() error { return nil }); result.Outcome != applications.ConnectOutcomeApplied {
					t.Fatalf("Connect: %+v", result)
				}
				for _, resource := range []string{instrument.Card0, instrument.Memory} {
					current := r.policy.ReadRule(run.subject, resourceservice.ActionHold, resource)
					if current.Outcome != rwire.RuleReadOutcomeFound {
						t.Fatalf("Connect wrote no hold on %s: %+v", resource, current)
					}
					remove, err := r.policy.ChangeRule(current.Revision, run.subject, resourceservice.ActionHold, resource, rights.RuleEdit{By: run.f.panel, Exact: true}, func() error { return nil })
					if err != nil || remove.Outcome != rwire.PolicyEditOutcomeApplied {
						t.Fatal(remove, err)
					}
				}
				register()
			}
			for _, resource := range []string{instrument.Card0, instrument.Memory} {
				if read := r.policy.ReadRule(run.subject, resourceservice.ActionHold, resource); read.Outcome != rwire.RuleReadOutcomeUnknown {
					t.Fatalf("a registration wrote a hold on %s: %+v", resource, read)
				}
			}
		})
	}
}

// standingReceipt is the id of app's standing Connect receipt.
func standingReceipt(t *testing.T, r *runtimeRights, app string) string {
	t.Helper()
	id, ok := r.policy.StandingConnectReceipt(t.Context(), app)
	if !ok {
		t.Fatalf("%s holds no Connect receipt", app)
	}
	return id
}
