//go:build windows

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

const (
	updateClaudeHelper   = "oa-claude-integration"
	updateOpenCodeHelper = "oa-opencode-integration"
)

func integrationUpdateSources(t *testing.T) map[string]string {
	t.Helper()
	return map[string]string{
		updateClaudeHelper:   privateInput(t, "..", "adopters", "claude", "manifest"),
		updateOpenCodeHelper: privateInput(t, "..", "adopters", "opencode", "integration", "manifest"),
	}
}

func writeAgentHelperFolder(t *testing.T, root, helper string, plus bool) {
	t.Helper()
	sources := integrationUpdateSources(t)
	raw, err := os.ReadFile(filepath.Join(sources[helper], "application-manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	panel, err := os.ReadFile(filepath.Join(sources[helper], "panel-manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(root, helper)
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, helper+".exe"), manifestPE(raw, plus), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, helper+".panel-manifest.json"), panel, 0o600); err != nil {
		t.Fatal(err)
	}
}

func agentRulePermitted(t *testing.T, run *unsignedRun, subject rwire.Subject, action, resource string) bool {
	t.Helper()
	read := run.f.a.rights.policy.ReadRule(subject, action, resource)
	return read.Record != nil && read.Record.Rule.Permit
}

func agentEnrollmentState(t *testing.T, run *unsignedRun, name string) applications.AgentEnrollmentState {
	t.Helper()
	read := run.d.currentAgentEnrollment(run.ctx, name)
	if read.Enrollment == nil {
		return applications.AgentEnrollmentStateNone
	}
	return read.Enrollment.State
}

func agentEntryFor(t *testing.T, run *unsignedRun, name string) (applicationV3Registration, bool) {
	t.Helper()
	run.d.mu.Lock()
	defer run.d.mu.Unlock()
	e, ok := run.d.v3.entries[name]
	return e, ok
}

// agentMarkFor returns name's enrollment mark and the file key of the image its
// entry holds.
func agentMarkFor(t *testing.T, run *unsignedRun, name string) (selfMark, string) {
	t.Helper()
	run.d.mu.Lock()
	defer run.d.mu.Unlock()
	return run.d.unconfirmed[name], run.d.v3.files[name].Source.FileKey
}

// An update reinstalls each integration helper at the same place: the old
// integration MSI removes its folder and the new one puts a new image there,
// while the runtime runs. The person's Connect and saved message permissions
// stay, in both directions; the person's own Remove still ends the connection.
//
// The turn_on round starts from an app the person turned off and on on the
// Apps page: its connection rests on Turn on and names no question.
func TestIntegrationUpdateKeepsTheConnectAndSavedMessagePermissions(t *testing.T) {
	for _, basis := range []string{agentBasisQuestion, agentBasisTurnOn} {
		t.Run(basis, func(t *testing.T) { integrationUpdateKeepsTheConnect(t, basis) })
	}
}

func integrationUpdateKeepsTheConnect(t *testing.T, basis string) {
	var once sync.Once
	run, root := discoverAgentHelpers(t, func(run *unsignedRun, helper string) {
		once.Do(func() {
			agent1478Attach(t, run.selfRegisteredRun)
			r := run.f.a.rights
			if err := r.policy.RegisterAction(grants.ApplicationReceiveAction); err != nil {
				t.Fatal(err)
			}
			if err := r.policy.RegisterAction(ActionApplicationMessage); err != nil {
				t.Fatal(err)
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
	helpers := []string{updateClaudeHelper, updateOpenCodeHelper}
	subjects := map[string]rwire.Subject{}
	for _, helper := range helpers {
		program := filepath.Join(root, helper, helper+".exe")
		subjects[helper] = rwire.Subject{Account: run.d.owner, Program: identity.NormalizeSubjectProgram(program)}
	}
	// The person connected both helpers (Keep) and allowed each to message the other.
	for _, helper := range helpers {
		agent1478Set(t, run.selfRegisteredRun, helper, "", true)
		question := agent1478Question(t, run.selfRegisteredRun, helper)
		answer(t, run.f, question.ID, "keep")
		agent1478Wait(t, run.selfRegisteredRun, helper, "enrolled")
		if basis == agentBasisTurnOn {
			on := run.d.currentAgentEnrollment(run.ctx, helper).Enrollment
			if on == nil {
				t.Fatalf("%s has no enrollment to turn off", helper)
			}
			off := agent1478Set(t, run.selfRegisteredRun, helper, on.Revision, false)
			if got := run.d.enrollByTurnOn(run.ctx, run.f.panel, helper, off.Revision, placeTurnOn{}, func() error { return nil }); got.Outcome != applications.OutcomeApplied {
				t.Fatalf("turn on %s: %+v", helper, got)
			}
		}
		if mark, _ := agentMarkFor(t, run, helper); mark.Agent.basis() != basis {
			t.Fatalf("%s starts with basis %q, want %q", helper, mark.Agent.basis(), basis)
		}
	}
	policy := run.f.a.rights.policy
	if err := policy.Set(subjects[updateClaudeHelper], ActionApplicationMessage, "app:"+updateOpenCodeHelper, true); err != nil {
		t.Fatal(err)
	}
	if err := policy.Set(subjects[updateOpenCodeHelper], ActionApplicationMessage, "app:"+updateClaudeHelper, true); err != nil {
		t.Fatal(err)
	}
	// Rights decides whether the new image continues the app; this says what
	// it answers for a test folder.
	continues, asked := true, map[string]int{}
	var continuesErr error
	run.d.imageContinues = func(_ context.Context, subject rwire.Subject, name, key, digest string) (bool, error) {
		if subject != subjects[name] || key == "" || digest == "" {
			t.Errorf("Rights was asked about %+v %q %q %q", subject, name, key, digest)
		}
		asked[name]++
		return continues, continuesErr
	}
	keeps := map[string]string{}
	places := map[string]enrollmentPlace{}
	for _, helper := range helpers {
		if agentEnrollmentState(t, run, helper) != applications.AgentEnrollmentStateEnrolled {
			t.Fatalf("%s is not enrolled before the update", helper)
		}
		program := filepath.Join(root, helper, helper+".exe")
		place, ok, err := run.d.enrollmentPlaceFor(run.ctx, helper, run.d.owner, program)
		if err != nil || !ok {
			t.Fatalf("%s has no stored place before the update: %v %v", helper, ok, err)
		}
		places[helper] = place
		before, _ := agentEntryFor(t, run, helper)
		keeps[helper] = before.KeepIdentity
		if !agentRulePermitted(t, run, subjects[helper], grants.ApplicationReceiveAction, "app:"+helper) {
			t.Fatalf("%s has no receive permit before the update", helper)
		}
		if !agentRulePermitted(t, run, subjects[updateClaudeHelper], ActionApplicationMessage, "app:"+updateOpenCodeHelper) ||
			!agentRulePermitted(t, run, subjects[updateOpenCodeHelper], ActionApplicationMessage, "app:"+updateClaudeHelper) {
			t.Fatal("saved message permissions are missing before the update")
		}
	}
	// The old integration packages remove their folders and the new ones
	// install a new helper image at the same place inside one Windows
	// Installer transaction.
	transaction := beginInstallerTransaction(t)
	for _, helper := range helpers {
		if err := os.RemoveAll(filepath.Join(root, helper)); err != nil {
			t.Fatal(err)
		}
	}
	run.discover(t)
	for _, helper := range helpers {
		writeAgentHelperFolder(t, root, helper, true)
	}
	transaction.end()
	// The new helper images register themselves when they start.
	for _, helper := range helpers {
		program := filepath.Join(root, helper, helper+".exe")
		registered := run.d.registerApplicationV3(run.ctx, subjects[helper], fileid.Self, program, "")
		if registered.Outcome != wire.ApplicationOutcomeApplied {
			t.Fatalf("%s did not register its new image: %+v", helper, registered)
		}
	}
	run.discover(t)
	for _, helper := range helpers {
		if e, ok := agentEntryFor(t, run, helper); !ok || e.State != "enabled" {
			t.Fatalf("%s lost its enabled registration across the update: %v %+v", helper, ok, e)
		}
		if state := agentEnrollmentState(t, run, helper); state != applications.AgentEnrollmentStateEnrolled {
			t.Fatalf("%s lost its Connect across the update: %s", helper, state)
		}
		if asked[helper] == 0 {
			t.Fatalf("%s kept its Connect without a Rights decision", helper)
		}
		if e, _ := agentEntryFor(t, run, helper); keeps[helper] == "" || e.KeepIdentity != keeps[helper] {
			t.Fatalf("%s changed its Keep identity across the update: %q, was %q", helper, e.KeepIdentity, keeps[helper])
		}
		// A wake and a message from another machine compare the image the
		// mark holds with the one that runs.
		if mark, key := agentMarkFor(t, run, helper); mark.ProgramKey != key {
			t.Fatalf("%s kept its Connect on the old image: %q, now %q", helper, mark.ProgramKey, key)
		}
		program := filepath.Join(root, helper, helper+".exe")
		place, ok, err := run.d.enrollmentPlaceFor(run.ctx, helper, run.d.owner, program)
		if err != nil || !ok || place.Identity != places[helper].Identity {
			t.Fatalf("%s lost its stored place identity across the update: %+v %v %v", helper, place, ok, err)
		}
		if !agentRulePermitted(t, run, subjects[helper], grants.ApplicationReceiveAction, "app:"+helper) {
			t.Fatalf("%s lost its receive permit across the update", helper)
		}
	}
	if !agentRulePermitted(t, run, subjects[updateClaudeHelper], ActionApplicationMessage, "app:"+updateOpenCodeHelper) {
		t.Fatal("Claude lost its saved permission to message OpenCode across the update")
	}
	if !agentRulePermitted(t, run, subjects[updateOpenCodeHelper], ActionApplicationMessage, "app:"+updateClaudeHelper) {
		t.Fatal("OpenCode lost its saved permission to message Claude across the update")
	}
	// An image Rights could not check now answers unavailable and keeps the
	// Connect: the next reading, once Rights decides, has it enrolled.
	continuesErr = errors.New("the signer record could not be read now")
	if err := os.RemoveAll(filepath.Join(root, updateOpenCodeHelper)); err != nil {
		t.Fatal(err)
	}
	writeAgentHelperFolder(t, root, updateOpenCodeHelper, true)
	if unread := run.d.registerApplicationV3(run.ctx, subjects[updateOpenCodeHelper], fileid.Self, filepath.Join(root, updateOpenCodeHelper, updateOpenCodeHelper+".exe"), ""); unread.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("the image Rights could not check did not register: %+v", unread)
	}
	if read := run.d.currentAgentEnrollment(run.ctx, updateOpenCodeHelper); read.Outcome != applications.OutcomeUnavailable || read.Reason != "rights" {
		t.Fatalf("an enrollment Rights could not check: %+v", read)
	}
	continuesErr = nil
	if state := agentEnrollmentState(t, run, updateOpenCodeHelper); state != applications.AgentEnrollmentStateEnrolled {
		t.Fatalf("the next reading after Rights decides: %s", state)
	}
	// An image Rights does not accept registers, and it gets neither the
	// Connect nor the Keep identity.
	continues = false
	if err := os.RemoveAll(filepath.Join(root, updateOpenCodeHelper)); err != nil {
		t.Fatal(err)
	}
	writeAgentHelperFolder(t, root, updateOpenCodeHelper, false)
	foreign := run.d.registerApplicationV3(run.ctx, subjects[updateOpenCodeHelper], fileid.Self, filepath.Join(root, updateOpenCodeHelper, updateOpenCodeHelper+".exe"), "")
	if foreign.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("the changed image did not register: %+v", foreign)
	}
	if state := agentEnrollmentState(t, run, updateOpenCodeHelper); state != applications.AgentEnrollmentStateNone {
		t.Fatalf("an image Rights does not accept is connected: %s", state)
	}
	if e, _ := agentEntryFor(t, run, updateOpenCodeHelper); e.KeepIdentity == keeps[updateOpenCodeHelper] {
		t.Fatal("an image Rights does not accept took over the Keep identity")
	}
	if mark, key := agentMarkFor(t, run, updateOpenCodeHelper); mark.ProgramKey == key {
		t.Fatal("the mark moved to an image Rights does not accept")
	}
	// A person's own Remove still ends the connection.
	entry, ok := agentEntryFor(t, run, updateClaudeHelper)
	if !ok {
		t.Fatal("Claude has no entry to remove")
	}
	if out := run.d.changeApplicationV3(run.ctx, run.f.panel, updateClaudeHelper, entry.Revision, "remove_person"); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("the person's Remove did not apply: %+v", out)
	}
	if _, ok := agentEntryFor(t, run, updateClaudeHelper); ok {
		t.Fatal("the person's Remove left Claude registered")
	}
	if state := agentEnrollmentState(t, run, updateClaudeHelper); state == applications.AgentEnrollmentStateEnrolled {
		t.Fatal("the person's Remove left Claude enrolled")
	}
	if agentRulePermitted(t, run, subjects[updateClaudeHelper], grants.ApplicationReceiveAction, "app:"+updateClaudeHelper) {
		t.Fatal("the person's Remove left Claude's receive permit")
	}
	program := filepath.Join(root, updateClaudeHelper, updateClaudeHelper+".exe")
	if _, ok, _ := run.d.enrollmentPlaceFor(run.ctx, updateClaudeHelper, run.d.owner, program); ok {
		t.Fatal("the person's Remove left Claude's stored place")
	}
}

// A helper of an enrolled app holds a chat while the app's package places a
// new image. The image registers itself through applications@3, and Rights
// does not accept it as the same app: the person is asked, and the chat
// keeps waiting for the running helper until the answer, however long it
// takes, so nothing starts in the chat and nobody else is asked meanwhile.
func TestIntegrationUpdateNotAcceptedWaitsForThePerson(t *testing.T) {
	lines := captureMovedHelperLog(t)
	var once sync.Once
	run, root := discoverAgentHelpers(t, func(run *unsignedRun, helper string) {
		once.Do(func() { agent1478Attach(t, run.selfRegisteredRun) })
	})
	helper, chat := updateOpenCodeHelper, "chat-update"
	endpoint := serveAgentHelpers(t, run)
	program := placeAgentHelper(t, root, helper, "")
	running := startAgentHelper(t, endpoint, program)
	if got := running.registerSelf(t); got.Outcome != applications.OutcomeApplied {
		t.Fatalf("the helper did not register its file: %+v", got)
	}
	agent1478Set(t, run.selfRegisteredRun, helper, "", true)
	answer(t, run.f, agent1478Question(t, run.selfRegisteredRun, helper).ID, "keep")
	agent1478Wait(t, run.selfRegisteredRun, helper, "enrolled")
	run.d.connectRules = run.f.a.rights
	openChatAnnounces(run.d)
	running.holdChat(t, helper, chat)
	run.d.mu.Lock()
	run.d.mu.Unlock()
	// The package moves the running file aside and places the new one; the
	// enrollment pass then finds a file its enrollment may still follow, and
	// the chat waits for the running helper.
	replaceAgentHelper(t, root, helper, " updated")
	if err := run.d.awaitNativeInboxEnrollment(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !chatReconnects(t, run.d, helper, chat) {
		t.Fatal("the chat of the running helper does not wait for the follow of the new file")
	}
	if got := startAgentHelper(t, endpoint, program).registerSelf(t); got.Outcome != applications.OutcomeApplied {
		t.Fatalf("the new image did not register: %+v", got)
	}
	if !strings.Contains(lines.String(), "its Connect waits for the person") {
		t.Fatalf("the registration did not wait for the person: %s", lines.String())
	}
	run.d.mu.Lock()
	later := run.d.now().Add(10 * reconnectBound)
	run.d.now = func() time.Time { return later }
	run.d.mu.Unlock()
	if !chatReconnects(t, run.d, helper, chat) {
		t.Fatal("the chat stopped waiting for the running helper while the person was asked")
	}
}
