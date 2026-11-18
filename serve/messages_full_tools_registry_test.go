package main

import (
	"os"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/grants"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	rclient "github.com/openabstractions/abstraction-rights/go/client"
)

// The runtime's start wires the application directory into the full-tools
// Allow: a registered sender is accepted, and the same sender after the
// person removes it is refused.
func TestFullToolsAllowAcceptsARegisteredSenderThroughTheRuntimeStart(t *testing.T) {
	run := newRemovalRun(t)
	if out := run.register("claude", "Claude"); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("register: %+v", out)
	}
	receiver := rights.Subject{Account: run.d.owner, Program: run.program}
	rules := []rclient.PolicyRule{{Subject: receiver, Action: grants.ApplicationMessageFullToolsAction, Resource: grants.MessageFullToolsChatResource("claude", "source")}}
	if err := run.policy.fullToolsSendersPresent(rules); err != nil {
		t.Fatal("a registered sender was refused:", err)
	}
	if out := run.removeForPerson("claude"); out.Outcome != applications.OutcomeApplied {
		t.Fatalf("remove: %+v", out)
	}
	if err := run.policy.fullToolsSendersPresent(rules); err == nil {
		t.Fatal("a removed sender was accepted")
	}
}

// A removals record found unreadable at start is set aside, and once the
// application directory is wired the full-tools rules naming senders that
// are no longer registered go; the rules of registered senders stay.
func TestUnreadableRemovalsRecordSweepsRulesOfUnregisteredSenders(t *testing.T) {
	skipWithoutScreenSession(t)
	ctx := t.Context()
	options, _ := isolatedRuntime(t)
	start := func() (*runtimeRights, *applicationsHost) {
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
		if err := host.directory.attachApplicationV3(ctx, registration1459Decoder); err != nil {
			t.Fatal(err)
		}
		questions.keepAgentEnrollments(ctx, host.directory)
		return policy, host
	}
	policy, host := start()
	program := registration1459Program("comfyui-connector.exe")
	self := rights.Subject{Account: host.directory.owner, Program: program}
	if err := policy.install([]string{ActionApplicationRegisterSelf, grants.ApplicationMessageFullToolsAction, grants.ApplicationReceiveAction}, nil); err != nil {
		t.Fatal(err)
	}
	if err := policy.policy.Set(self, ActionApplicationRegisterSelf, "account", true); err != nil {
		t.Fatal(err)
	}
	v, f := registration1459File(t, "comfyui", program, "ComfyUI")
	if out := host.directory.publishApplicationV3(ctx, v, f, "self", ""); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("register: %+v", out)
	}
	receiver := rights.Subject{Account: host.directory.owner, Program: registration1459Program("opencode-helper.exe")}
	kept := grants.MessageFullToolsChatResource("comfyui", "source")
	gone := grants.MessageFullToolsChatResource("removed-agent", "source")
	for _, resource := range []string{kept, gone, "app:removed-agent"} {
		if err := policy.policy.Set(receiver, grants.ApplicationMessageFullToolsAction, resource, true); err != nil {
			t.Fatal(err)
		}
	}
	// The receiver still holds its receive name; the removed receiver holds
	// neither a name nor a registration.
	if err := policy.policy.Set(receiver, grants.ApplicationReceiveAction, "app:opencode", true); err != nil {
		t.Fatal(err)
	}
	removed := rights.Subject{Account: host.directory.owner, Program: registration1459Program("removed-receiver.exe")}
	if err := policy.policy.Set(removed, grants.ApplicationMessageFullToolsAction, kept, true); err != nil {
		t.Fatal(err)
	}
	record := policy.fullTools.record.path
	host.Close()
	policy.close()
	if err := os.WriteFile(record, []byte("not a record"), 0o600); err != nil {
		t.Fatal(err)
	}

	policy, host = start()
	t.Cleanup(func() { host.Close(); policy.close() })
	if policy.fullTools.recordLost() {
		t.Fatal("a sweep that read every registration left the loss open")
	}
	found := func(resource string) bool {
		return policy.policy.ReadRule(receiver, grants.ApplicationMessageFullToolsAction, resource).Outcome == rights.RuleReadOutcomeFound
	}
	if !found(kept) {
		t.Fatal("the rule naming a registered sender was removed")
	}
	if found(gone) || found("app:removed-agent") {
		t.Fatal("a rule naming an unregistered sender survived the lost record")
	}
	if policy.policy.ReadRule(removed, grants.ApplicationMessageFullToolsAction, kept).Outcome == rights.RuleReadOutcomeFound {
		t.Fatal("a rule of a receiving app that is no longer registered survived the lost record")
	}
}
