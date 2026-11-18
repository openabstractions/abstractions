package main

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// This fixture uses the same persisted edit that the Panel's exact Remove
// sends through RevokeRule. The operator admission is already established in
// the fixture. No provider supervisor is served and no service is called.
type storePermissionFixture struct {
	rights    *runtimeRights
	providers *runtimeProviders
	sweep     func()
	subject   rwire.Subject
	resource  string
}

func newStorePermissionFixture(t *testing.T) storePermissionFixture {
	t.Helper()
	r, providers, operator := storeRulesFixture(t)
	t.Cleanup(r.close)
	target := addInertStoreDeclaration(t, r, providers, "oa-setup-picture", "oa-picture")
	f := storePermissionFixture{rights: r, providers: providers, sweep: writeStoreRules(operator, providers),
		subject: target, resource: ResourceStore("oa-picture")}
	f.sweep()
	f.requireSweepPermit(t, r, target, f.resource)
	return f
}

func addInertStoreDeclaration(t *testing.T, r *runtimeRights, providers *runtimeProviders, name, store string) rwire.Subject {
	t.Helper()
	program := filepath.Join(t.TempDir(), "inventoryd.exe")
	if err := os.WriteFile(program, []byte("inert stored declaration fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, revision, err := providers.read()
	if err != nil {
		t.Fatal(err)
	}
	decl := declarationOf(wire.Declaration{
		Name: name, Program: program, Endpoint: name, Arguments: []string{},
		Transport: wire.DeclarationTransportNative, Activation: wire.ActivationOnDemand,
		Contracts: []string{storageInventorySource}, Resources: []string{ResourceStore(store)},
	})
	change := providers.add(revision, providerFile{
		Version: providerFileVersion, Declaration: decl, DeclaredBy: r.operators[1],
	})
	if change.Outcome != wire.DeclarationEditOutcomeApplied || providers.serving {
		t.Fatalf("inert declaration did not persist without serving: %+v", change)
	}
	return rwire.Subject{Account: r.owner, Program: program}
}

func (f storePermissionFixture) read(r *runtimeRights) rwire.RuleRead {
	return r.policy.ReadRule(f.subject, ActionInventoryProvide, f.resource)
}

func (f storePermissionFixture) panelEdit(t *testing.T, permit *bool) rwire.RuleRead {
	t.Helper()
	panel, err := rights.NormalizeDecisionSubject(rwire.Subject{Account: f.rights.owner, Program: f.rights.operators[1]})
	if err != nil {
		t.Fatal(err)
	}
	read := f.read(f.rights)
	change, err := f.rights.policy.ChangeRuleContext(t.Context(), read.Revision, f.subject, ActionInventoryProvide, f.resource,
		rights.RuleEdit{Permit: permit, By: panel}, func() error { return nil })
	if err != nil || change.Outcome != rwire.PolicyEditOutcomeApplied || change.Revision == read.Revision {
		t.Fatalf("the Panel policy edit was not persisted at a new revision: %+v %v", change, err)
	}
	after := f.read(f.rights)
	if permit == nil {
		if after.Outcome != rwire.RuleReadOutcomeUnknown {
			t.Fatalf("Remove must delete the exact rule without becoming Block: %+v", after)
		}
	} else if after.Outcome != rwire.RuleReadOutcomeFound || after.Record == nil || after.Record.Rule.Permit != *permit ||
		after.Record.SetBy != panel || after.Record.Why == providerAddWhy {
		t.Fatalf("the explicit Panel decision was not recorded: %+v", after)
	}
	return after
}

func (f storePermissionFixture) restartSweep(t *testing.T, before rwire.RuleRead) *runtimeRights {
	t.Helper()
	state := filepath.Dir(filepath.Dir(f.rights.path))
	reopened := testRights(t, state)
	t.Cleanup(reopened.close)
	if reopened.path != f.rights.path {
		t.Fatalf("reopened a different policy: %s", reopened.path)
	}
	if err := reopened.install([]string{ActionProviderManage, ActionInventoryProvide}, nil); err != nil {
		t.Fatal(err)
	}
	afterReopen := f.read(reopened)
	if afterReopen.Outcome != before.Outcome || !reflect.DeepEqual(afterReopen.Record, before.Record) {
		t.Fatalf("reopening changed the stored exact rule before the sweep: %+v", afterReopen)
	}
	control := addInertStoreDeclaration(t, reopened, f.providers, "startup-control", "startup-control")
	operator := &inferenceOperator{credentials: &runtimeCredentials{runtimeRights: reopened}, providers: f.providers}
	writeStoreRules(operator, f.providers)()
	f.requireSweepPermit(t, reopened, control, ResourceStore("startup-control"))
	return reopened
}

func (f storePermissionFixture) refreshSweep(t *testing.T) *runtimeRights {
	t.Helper()
	f.providers.watchDeclarations(f.sweep)
	control := addInertStoreDeclaration(t, f.rights, f.providers, "refresh-control", "refresh-control")
	f.requireSweepPermit(t, f.rights, control, ResourceStore("refresh-control"))
	return f.rights
}

func (f storePermissionFixture) requireSweepPermit(t *testing.T, r *runtimeRights, subject rwire.Subject, resource string) {
	t.Helper()
	read := r.policy.ReadRule(subject, ActionInventoryProvide, resource)
	if read.Outcome != rwire.RuleReadOutcomeFound || read.Record == nil || !read.Record.Rule.Permit || read.Record.Why != providerAddWhy {
		t.Fatalf("the store sweep did not write its control permission for %s: %+v", resource, read)
	}
}

func TestPanelRemovedStorePermissionSurvivesSweep(t *testing.T) {
	for _, boundary := range []string{"policy reopen and startup", "declaration refresh"} {
		t.Run(boundary, func(t *testing.T) {
			f := newStorePermissionFixture(t)
			removed := f.panelEdit(t, nil)
			var r *runtimeRights
			if boundary == "policy reopen and startup" {
				r = f.restartSweep(t, removed)
			} else {
				r = f.refreshSweep(t)
			}
			if got := f.read(r); got.Outcome != rwire.RuleReadOutcomeUnknown {
				t.Fatalf("%s restored or changed a permission the person removed: %+v", boundary, got)
			}
		})
	}
}

func TestPanelBlockAndExplicitRegrantRemainSeparateFromSweep(t *testing.T) {
	for _, action := range []string{"Block", "explicit grant after Remove"} {
		for _, boundary := range []string{"policy reopen and startup", "declaration refresh"} {
			t.Run(action+"/"+boundary, func(t *testing.T) {
				f := newStorePermissionFixture(t)
				permit := action != "Block"
				if permit {
					f.panelEdit(t, nil)
				}
				manual := f.panelEdit(t, &permit)
				var r *runtimeRights
				if boundary == "policy reopen and startup" {
					r = f.restartSweep(t, manual)
				} else {
					r = f.refreshSweep(t)
				}
				if got := f.read(r); got.Outcome != rwire.RuleReadOutcomeFound || !reflect.DeepEqual(got.Record, manual.Record) {
					t.Fatalf("%s changed the person's %s: %+v", boundary, action, got)
				}
			})
		}
	}
}
