//go:build windows

package main

import (
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/grants"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstraction-storage/go/layout"
)

// Each agent integration MSI installs <helper>\<helper>.exe and
// <helper>\<helper>.panel-manifest.json under the machine integrations root.
// Discovery registers each helper from that layout, with the application
// manifest the shared builder links into it.
func TestIntegrationDiscoveryRegistersEachAgentHelperAsTheMSIPlacesIt(t *testing.T) {
	discoverAgentHelpersAsTheMSIPlacesThem(t, nil)
}

// An older per-account copy's legacy entry holds each helper's name: the
// scan replaces it with the installed helper, which takes over its rules.
func TestIntegrationDiscoveryReplacesTheLegacyEntryOfEachHelpersName(t *testing.T) {
	discoverAgentHelpersAsTheMSIPlacesThem(t, func(run *unsignedRun, helper string) {
		agent1478Register(t, run.selfRegisteredRun, helper, perAccountHelper(t, helper))
	})
}

func perAccountHelper(t *testing.T, helper string) string {
	t.Helper()
	config, err := layout.SetupConfig()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(config, "agent-integrations", helper+".exe")
}

// A legacy entry of another program, a name the person removed and a name
// the person answered Never allow keep the name: the installed helper takes
// nothing over and does not register.
func TestIntegrationDiscoveryLeavesNamesThePersonOrAnotherProgramHolds(t *testing.T) {
	const elsewhere, removed, refused = "oa-claude-integration", "oa-codex-integration", "oa-opencode-integration"
	other := filepath.Join(t.TempDir(), "other", elsewhere+".exe")
	run, root := discoverAgentHelpers(t, func(run *unsignedRun, helper string) {
		switch helper {
		case elsewhere:
			agent1478Register(t, run.selfRegisteredRun, helper, other)
		case removed:
			agent1478Register(t, run.selfRegisteredRun, helper, perAccountHelper(t, helper))
			if err := run.d.v3.recordRemoval(run.ctx, applicationRemoval{Application: helper, Title: helper, Revision: "removed"}); err != nil {
				t.Fatal(err)
			}
		case refused:
			agent1478Register(t, run.selfRegisteredRun, helper, perAccountHelper(t, helper))
			neverAllowName(t, run, helper, perAccountHelper(t, helper))
		}
	})
	run.d.mu.Lock()
	defer run.d.mu.Unlock()
	for helper, legacy := range map[string]string{elsewhere: other, removed: perAccountHelper(t, removed), refused: perAccountHelper(t, refused)} {
		if f, ok := run.d.v3.files[helper]; ok && oasetup.SamePrograms(f.Source.Program, filepath.Join(root, helper, helper+".exe")) {
			t.Errorf("%s registered the installed helper", helper)
		}
		if held, ok := run.d.descriptors[helper]; !ok || !oasetup.SamePrograms(held.Program, legacy) {
			t.Errorf("%s: the legacy entry changed: %v %+v", helper, ok, held)
		}
	}
}

func discoverAgentHelpersAsTheMSIPlacesThem(t *testing.T, before func(run *unsignedRun, helper string)) {
	run, root := discoverAgentHelpers(t, before)
	run.d.mu.Lock()
	defer run.d.mu.Unlock()
	for _, helper := range agentHelperNames {
		f, ok := run.d.v3.files[helper]
		if !ok || !oasetup.SamePrograms(f.Source.Program, filepath.Join(root, helper, helper+".exe")) {
			t.Errorf("%s is not registered from its integration folder: %v %+v", helper, ok, f.Source)
		}
		if legacy, ok := run.d.descriptors[helper]; ok && !oasetup.SamePrograms(legacy.Program, filepath.Join(root, helper, helper+".exe")) {
			t.Errorf("%s keeps the legacy entry of %s", helper, legacy.Program)
		}
	}
}

// neverAllowName writes the person's Never allow on name's receive for
// program: a deny rule through the rights policy edit the Panel uses.
func neverAllowName(t *testing.T, run *unsignedRun, name, program string) {
	t.Helper()
	policy := run.f.a.rights.policy
	if err := policy.RegisterAction(grants.ApplicationReceiveAction); err != nil {
		t.Fatal(err)
	}
	snapshot, err := policy.OperatorSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	deny := false
	edit, err := policy.ChangeRule(snapshot.Revision, rwire.Subject{Account: run.d.owner, Program: program},
		grants.ApplicationReceiveAction, "app:"+name, rights.RuleEdit{Permit: &deny, By: run.f.panel, Why: "the person's Never allow", Exact: true},
		func() error { return nil })
	if err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatalf("never allow %s: %s %v", name, edit.Outcome, err)
	}
}

var agentHelperNames = []string{"oa-claude-integration", "oa-codex-integration", "oa-opencode-integration"}

// discoverAgentHelpers lays each agent's helper out as its MSI installs it,
// runs before for each helper, and runs one discovery pass.
func discoverAgentHelpers(t *testing.T, before func(run *unsignedRun, helper string)) (*unsignedRun, string) {
	return discoverAgentHelpersFrom(t, currentAgentHelperManifests(t), before)
}

// currentAgentHelperManifests names the folder of each agent helper's
// documents in this release.
func currentAgentHelperManifests(t *testing.T) map[string]string {
	return map[string]string{
		"oa-claude-integration":   privateInput(t, "..", "adopters", "claude", "manifest"),
		"oa-codex-integration":    filepath.Join("testdata", "agent-helpers", "oa-codex-integration"),
		"oa-opencode-integration": privateInput(t, "..", "adopters", "opencode", "integration", "manifest"),
	}
}

// discoverAgentHelpersFrom is discoverAgentHelpers with each helper's
// documents read from the folder manifests names.
func discoverAgentHelpersFrom(t *testing.T, manifests map[string]string, before func(run *unsignedRun, helper string)) (*unsignedRun, string) {
	run, root := newIntegrationRun(t)
	// The runtime's selector catalogue, as a start with application logs loads it.
	catalog, err := grants.SelectorPermissionDefinitions(grants.SelectorServices{ApplicationLogs: true})
	if err != nil {
		t.Fatal(err)
	}
	run.f.a.rights.policy.Definitions = catalog
	gateway := &applicationV3Gateway{directory: run.d, policy: run.f.a.rights}
	if err := run.d.attachApplicationV3(run.ctx, gateway.decoder); err != nil {
		t.Fatal(err)
	}
	for helper, source := range manifests {
		raw, err := os.ReadFile(filepath.Join(source, "application-manifest.json"))
		if err != nil {
			t.Fatal(err)
		}
		panel, err := os.ReadFile(filepath.Join(source, "panel-manifest.json"))
		if err != nil {
			t.Fatal(err)
		}
		folder := filepath.Join(root, helper)
		if err := os.MkdirAll(folder, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(folder, helper+".exe"), manifestPE(raw, false), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(folder, helper+".panel-manifest.json"), panel, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if before != nil {
		run.d.takeOverName = run.f.a.rights.takeOverName
		for helper := range manifests {
			before(run, helper)
		}
	}
	run.d.nameRefused = run.f.a.rights.nameRefused
	run.discover(t)
	return run, root
}
