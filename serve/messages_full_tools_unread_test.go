package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/grants"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// After a lost removals record, a receiving app whose registration cannot
// be read keeps its full-tools rule, and the rule is not in force. The loss
// stays: the next start finishes the sweep, and so does a registration
// change in the same run.
func TestLostRemovalsSweepFinishesOnceEveryRegistrationIsRead(t *testing.T) {
	skipWithoutScreenSession(t)
	ctx := t.Context()
	options, _ := isolatedRuntime(t)
	unreadable := errors.New("registration unreadable")
	start := func(failing *bool) (*runtimeRights, *applicationsHost) {
		t.Helper()
		policy, err := composeRights(options)
		closeRightsAtCleanup(t, policy)
		if err != nil {
			t.Fatal(err)
		}
		questions, err := composeOpenAsks(t, options, policy, func(error) {})
		if err != nil {
			t.Fatal(err)
		}
		host, _, err := composeApplications(ctx, options, policy, func(error) {})
		if err != nil {
			t.Fatal(err)
		}
		read := policy.fullToolsProgramRegistered
		policy.fullToolsProgramRegistered = func(ctx context.Context, program string) (bool, error) {
			if *failing {
				return false, unreadable
			}
			return read(ctx, program)
		}
		if err := host.directory.attachApplicationV3(ctx, registration1459Decoder); err != nil {
			t.Fatal(err)
		}
		questions.keepAgentEnrollments(ctx, host.directory)
		return policy, host
	}
	failing := false
	policy, host := start(&failing)
	if err := policy.install([]string{ActionApplicationRegisterSelf, grants.ApplicationMessageFullToolsAction, grants.ApplicationReceiveAction}, nil); err != nil {
		t.Fatal(err)
	}
	sender := registration1459Program("comfyui-connector.exe")
	if err := policy.policy.Set(rights.Subject{Account: host.directory.owner, Program: sender}, ActionApplicationRegisterSelf, "account", true); err != nil {
		t.Fatal(err)
	}
	v, f := registration1459File(t, "comfyui", sender, "ComfyUI")
	if out := host.directory.publishApplicationV3(ctx, v, f, "self", ""); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("register: %+v", out)
	}
	removed := rights.Subject{Account: host.directory.owner, Program: registration1459Program("removed-receiver.exe")}
	resource := grants.MessageFullToolsChatResource("comfyui", "source")
	if err := policy.policy.Set(removed, grants.ApplicationMessageFullToolsAction, resource, true); err != nil {
		t.Fatal(err)
	}
	record := policy.fullTools.record.path
	host.Close()
	policy.close()
	if err := os.WriteFile(record, []byte("not a record"), 0o600); err != nil {
		t.Fatal(err)
	}
	found := func(policy *runtimeRights) bool {
		read, _ := policy.policy.ReadRuleForRestore(ctx, removed, grants.ApplicationMessageFullToolsAction, resource)
		return read.Outcome == rights.RuleReadOutcomeFound
	}
	inForce := func(policy *runtimeRights) bool {
		return policy.decide(ctx, removed, grants.ApplicationMessageFullToolsAction, resource).Outcome == rights.DecisionOutcomePermitted
	}

	failing = true
	policy, host = start(&failing)
	if !found(policy) || inForce(policy) || !policy.fullTools.recordLost() {
		t.Fatalf("unread receiver: rule kept %v, in force %v, loss held %v", found(policy), inForce(policy), policy.fullTools.recordLost())
	}
	host.Close()
	policy.close()

	// The next start reads every registration and finishes the sweep.
	failing = false
	policy, host = start(&failing)
	if found(policy) || policy.fullTools.recordLost() {
		t.Fatalf("next start: rule kept %v, loss held %v", found(policy), policy.fullTools.recordLost())
	}
	if err := policy.policy.Set(removed, grants.ApplicationMessageFullToolsAction, resource, true); err != nil {
		t.Fatal(err)
	}
	host.Close()
	policy.close()

	// In one run: the rule is out of force until a registration change.
	if err := os.WriteFile(record, []byte("not a record"), 0o600); err != nil {
		t.Fatal(err)
	}
	failing = true
	policy, host = start(&failing)
	t.Cleanup(func() { host.Close(); policy.close() })
	if !found(policy) || inForce(policy) || !policy.fullTools.recordLost() {
		t.Fatalf("unread receiver in the run: rule kept %v, in force %v", found(policy), inForce(policy))
	}
	failing = false
	v, f = registration1459File(t, "comfyui", sender, "ComfyUI again")
	if out := host.directory.publishApplicationV3(ctx, v, f, "self", ""); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("change: %+v", out)
	}
	if found(policy) || policy.fullTools.recordLost() {
		t.Fatalf("after a registration change: rule kept %v, loss held %v", found(policy), policy.fullTools.recordLost())
	}
}

// The note that a removals record was lost is on disk before the record is
// set aside: a runtime that stops between the two finds the loss at its
// next start.
func TestLostRemovalsNoteComesBeforeTheSetAside(t *testing.T) {
	dir, copied := t.TempDir(), t.TempDir()
	path := filepath.Join(dir, "full-tools-removals.json")
	if err := os.WriteFile(path, []byte("not a record"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := newFullToolsRemovals(path, nil)
	note := f.noteLoss
	f.record.beforeSetAside = func() {
		note()
		// The runtime stops here: the disk as it stands is the next start's.
		for _, name := range []string{"full-tools-removals.json", "full-tools-removals.json.sweep"} {
			raw, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil {
				t.Fatalf("%s at the stop: %v", name, err)
			}
			if err := os.WriteFile(filepath.Join(copied, name), raw, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	f.load()
	if !f.recordLost() {
		t.Fatal("the loss was not held in this run")
	}
	next := newFullToolsRemovals(filepath.Join(copied, "full-tools-removals.json"), nil)
	next.load()
	if !next.recordLost() {
		t.Fatal("a start after a stop between the note and the set-aside forgot the loss")
	}
	// A start that finds the record already set aside reads the note.
	again := newFullToolsRemovals(path, nil)
	again.load()
	if !again.recordLost() {
		t.Fatal("the note did not carry the loss to the next start")
	}
}

// A note that cannot be written leaves the loss held in this run, and a
// note that cannot be read counts as a loss.
func TestLostRemovalsNoteFailuresHoldTheLoss(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "full-tools-removals.json")
	if err := os.WriteFile(path, []byte("not a record"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A folder where the note goes makes its write fail.
	if err := os.MkdirAll(path+".sweep", 0o700); err != nil {
		t.Fatal(err)
	}
	f := newFullToolsRemovals(path, nil)
	f.load()
	if !f.recordLost() || !f.unreadProgram(`C:\Apps\receiver.exe`) {
		t.Fatal("a note that could not be written dropped the loss in this run")
	}

	clean := filepath.Join(t.TempDir(), "full-tools-removals.json")
	saved := statSweepNote
	t.Cleanup(func() { statSweepNote = saved })
	statSweepNote = func(string) (os.FileInfo, error) { return nil, os.ErrPermission }
	unreadable := newFullToolsRemovals(clean, nil)
	unreadable.load()
	if !unreadable.recordLost() {
		t.Fatal("an unreadable note counted as no loss")
	}
}
