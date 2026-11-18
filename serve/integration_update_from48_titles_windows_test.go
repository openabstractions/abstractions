//go:build windows

package main

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// The update from .48 to this release gives each agent helper its new
// title: "Claude integration" reads "Claude", and likewise for Codex and
// OpenCode, in the title and in the reasons its requests give. Each helper
// is reinstalled at its place with .48's real documents before and this
// release's after. The person's Connect, its Keep identity and the saved
// message permission stay, and nobody is asked.
func TestUpdateFrom48KeepsTheConnectUnderNewTitles(t *testing.T) {
	before := map[string]string{}
	for _, helper := range agentHelperNames {
		before[helper] = filepath.Join("testdata", "agent-helpers-48", helper)
	}
	var once sync.Once
	run, root := discoverAgentHelpersFrom(t, before, func(run *unsignedRun, helper string) {
		once.Do(func() {
			agent1478Attach(t, run.selfRegisteredRun)
			r := run.f.a.rights
			for _, action := range []string{grants.ApplicationReceiveAction, ActionApplicationMessage} {
				if err := r.policy.RegisterAction(action); err != nil {
					t.Fatal(err)
				}
			}
			run.d.receiveGrant = r.receiveGrant
			run.d.receiveReleased = r.releaseReceiveName
			run.d.roleDecode = func([]byte, string) (bool, error) { return false, nil }
			r.applications = run.d
			run.f.a.keepAgentEnrollments(run.ctx, run.d)
			if err := r.configureMessagePermits(run.d); err != nil {
				t.Fatal(err)
			}
		})
	})
	subjects := map[string]rwire.Subject{}
	keeps := map[string]string{}
	for _, helper := range agentHelperNames {
		program := filepath.Join(root, helper, helper+".exe")
		subjects[helper] = rwire.Subject{Account: run.d.owner, Program: identity.NormalizeSubjectProgram(program)}
		agent1478Set(t, run.selfRegisteredRun, helper, "", true)
		answer(t, run.f, agent1478Question(t, run.selfRegisteredRun, helper).ID, "keep")
		agent1478Wait(t, run.selfRegisteredRun, helper, "enrolled")
		if title := helperTitle(t, run, helper); title != map[string]string{"oa-claude-integration": "Claude integration", "oa-codex-integration": "Codex integration", "oa-opencode-integration": "OpenCode integration"}[helper] {
			t.Fatalf("%s reads %q under .48's documents", helper, title)
		}
		e, _ := agentEntryFor(t, run, helper)
		keeps[helper] = e.KeepIdentity
	}
	policy := run.f.a.rights.policy
	if err := policy.Set(subjects["oa-claude-integration"], ActionApplicationMessage, "app:oa-codex-integration", true); err != nil {
		t.Fatal(err)
	}
	// Rights decides whether the new image continues the app; this says what
	// it answers for a test folder.
	run.d.imageContinues = func(context.Context, rwire.Subject, string, string, string) (bool, error) { return true, nil }

	// The old packages remove their folders and the new ones install this
	// release's images at the same places in one Windows Installer
	// transaction; the new images register themselves when they start.
	transaction := beginInstallerTransaction(t)
	for _, helper := range agentHelperNames {
		if err := os.RemoveAll(filepath.Join(root, helper)); err != nil {
			t.Fatal(err)
		}
	}
	run.discover(t)
	for helper, source := range currentAgentHelperManifests(t) {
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
		if err := os.WriteFile(filepath.Join(folder, helper+".exe"), manifestPE(raw, true), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(folder, helper+".panel-manifest.json"), panel, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	transaction.end()
	for _, helper := range agentHelperNames {
		if out := run.d.registerApplicationV3(run.ctx, subjects[helper], fileid.Self, filepath.Join(root, helper, helper+".exe"), ""); out.Outcome != wire.ApplicationOutcomeApplied {
			t.Fatalf("%s did not register its new image: %+v", helper, out)
		}
	}
	run.discover(t)
	for _, helper := range agentHelperNames {
		if title := helperTitle(t, run, helper); title != map[string]string{"oa-claude-integration": "Claude", "oa-codex-integration": "Codex", "oa-opencode-integration": "OpenCode"}[helper] {
			t.Fatalf("%s reads %q after the update", helper, title)
		}
		if state := agentEnrollmentState(t, run, helper); state != applications.AgentEnrollmentStateEnrolled {
			t.Fatalf("%s lost its Connect under its new title: %s", helper, state)
		}
		if e, _ := agentEntryFor(t, run, helper); keeps[helper] == "" || e.KeepIdentity != keeps[helper] {
			t.Fatalf("%s changed its Keep identity: %q, was %q", helper, e.KeepIdentity, keeps[helper])
		}
	}
	if !agentRulePermitted(t, run, subjects["oa-claude-integration"], ActionApplicationMessage, "app:oa-codex-integration") {
		t.Fatal("Claude lost its saved permission to message Codex")
	}
	if open := run.f.a.book.List(true); len(open) != 0 {
		t.Fatalf("the update asked the person: %v", open)
	}
}

// helperTitle is the title name's kept registration gives it.
func helperTitle(t *testing.T, run *unsignedRun, name string) string {
	t.Helper()
	run.d.mu.Lock()
	defer run.d.mu.Unlock()
	f := run.d.v3.files[name]
	v, _, err := run.d.v3.decode(f.Raw, f.Source.Program, nil)
	if err != nil {
		t.Fatalf("%s's kept registration does not read: %v", name, err)
	}
	return v.Title
}
