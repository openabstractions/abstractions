package main

import (
	"context"
	"strings"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

func testAgentHost(signer, family, program string) *registrationwire.AgentHost {
	return &registrationwire.AgentHost{Signer: signer, PackageFamily: family, Program: program}
}

// An added, changed or dropped agent_host never stops the connection. A host
// with another signer or package family loses only the right to answer
// questions, which the host declared now asks for at its first answering
// attempt. A changed path under the same signer carries with no answer.
func TestAddedOrChangedHostHoldsOnlyAnswering(t *testing.T) {
	cases := []struct {
		name          string
		before, after *registrationwire.AgentHost
		change        string
	}{
		{"no host", nil, nil, ""},
		{"same host, new program path", testAgentHost("s", "f", "a.exe"), testAgentHost("s", "f", "b.exe"), ""},
		{"another signer", testAgentHost("s", "f", "a.exe"), testAgentHost("t", "f", "a.exe"), "changed"},
		{"another package family", testAgentHost("s", "f", "a.exe"), testAgentHost("s", "g", "a.exe"), "changed"},
		{"host added", nil, testAgentHost("s", "f", "a.exe"), "added"},
		{"host dropped", testAgentHost("s", "f", "a.exe"), nil, "dropped"},
	}
	for _, c := range cases {
		if got := (agentHostCarry{before: c.before, after: c.after}).change(); got != c.change {
			t.Errorf("%s: change %q, want %q", c.name, got, c.change)
		}
	}

	run, policy := receiverPathRun(t)
	ctx, f := run.ctx, run.f
	before := agentHostPath
	agentHostPath = func(declared string) (string, bool) { return declared, true }
	t.Cleanup(func() { agentHostPath = before })
	answers := func(s rwire.Subject) bool {
		got := policy.ReadRule(s, rights.MetaAnswerAction, rights.MetaScopeApps)
		return got.Outcome == rwire.RuleReadOutcomeFound && got.Record != nil && got.Record.Rule.Permit
	}
	for _, s := range []rwire.Subject{f.lemonade, f.comfy} {
		if err := policy.Set(s, rights.MetaAnswerAction, rights.MetaScopeApps, true); err != nil {
			t.Fatal(err)
		}
	}
	// Added and same-signer updates leave every right to answer.
	f.a.rights.agentHostCarried(ctx, agentHostCarry{name: "drafts", after: testAgentHost("s", "f", f.lemonade.Program)})
	f.a.rights.agentHostCarried(ctx, agentHostCarry{name: "drafts", before: testAgentHost("s", "f", f.comfy.Program), after: testAgentHost("s", "f", f.lemonade.Program)})
	if !answers(f.lemonade) || !answers(f.comfy) {
		t.Fatal("an added host or a same-signer path change took a right to answer")
	}
	// Another signer: the earlier host's yes does not carry.
	f.a.rights.agentHostCarried(ctx, agentHostCarry{name: "drafts", before: testAgentHost("s", "f", f.lemonade.Program), after: testAgentHost("t", "f", f.lemonade.Program)})
	if answers(f.lemonade) {
		t.Fatal("the earlier signer's right to answer carried to another signer")
	}
	if !answers(f.comfy) {
		t.Fatal("another app's right to answer was removed")
	}
}

// After a carried update moves the receiver name, the newly declared host is
// its one holder and the old holder's permit is gone, with no question.
func TestCarryLeavesOneReceiverHolder(t *testing.T) {
	run, policy := receiverPathRun(t)
	ctx, d, f := run.ctx, run.d, run.f
	runAsImage(t, declaredHostTestKey)
	declareInstalledHosts(t, map[string]string{"drafts": f.lemonade.Program})
	if r := d.register(ctx, f.lemonade, wire.ApplicationDescriptor{Name: "drafts", Program: f.lemonade.Program, Title: "Drafts", StartGuidance: "Open"}); r.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("the declared host was not connected: %+v", r)
	}
	declareInstalledHosts(t, map[string]string{"drafts": f.comfy.Program})
	f.a.rights.agentHostCarried(ctx, agentHostCarry{name: "drafts", before: testAgentHost("s", "", "old.exe"), after: testAgentHost("t", "", "new.exe")})
	holder, held, err := policy.ExclusiveHolder(ctx, f.comfy.Account, grants.ApplicationReceiveAction, "app:drafts")
	if err != nil || !held || !identity.SameSubjectProgram(holder.Program, f.comfy.Program) {
		t.Fatalf("holder after the carry: %+v held=%t err=%v", holder, held, err)
	}
	if got := policy.ReadRule(f.lemonade, grants.ApplicationReceiveAction, "app:drafts"); got.Outcome == rwire.RuleReadOutcomeFound {
		t.Fatalf("the old holder kept its permit: %+v", got)
	}
	if q := receiveQuestions(run, f.comfy.Program, "drafts"); len(q) != 0 {
		t.Fatalf("the new host was asked %d questions", len(q))
	}
}

// The receiving program's change writes one Activity line naming the host.
func TestReceiverMoveIsInActivity(t *testing.T) {
	run, _ := receiverPathRun(t)
	ctx, d, f := run.ctx, run.d, run.f
	lines := &recordSink{}
	f.a.rights.elevated.logs = lines
	runAsImage(t, declaredHostTestKey)
	declareInstalledHosts(t, map[string]string{"drafts": f.lemonade.Program})
	if r := d.register(ctx, f.lemonade, wire.ApplicationDescriptor{Name: "drafts", Program: f.lemonade.Program, Title: "Drafts", StartGuidance: "Open"}); r.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("the declared host was not connected: %+v", r)
	}
	beforeHost := integrationDeclaredHost
	declareInstalledHosts(t, map[string]string{"drafts": f.comfy.Program})
	declared := integrationDeclaredHost
	integrationDeclaredHost = func(ctx2 context.Context, name string) (declaredHost, bool) {
		h, ok := declared(ctx2, name)
		h.Title = "Comfy\nDesktop"
		return h, ok
	}
	t.Cleanup(func() { integrationDeclaredHost = beforeHost })
	f.a.rights.agentHostCarried(ctx, agentHostCarry{name: "drafts", before: testAgentHost("s", "", "old.exe"), after: testAgentHost("t", "", "new.exe")})
	var moved []string
	lines.mu.Lock()
	for _, r := range lines.records {
		if r.Attrs["oa_event"] == "application.integration.host.moved" {
			moved = append(moved, r.Msg)
		}
	}
	lines.mu.Unlock()
	if len(moved) != 1 || moved[0] != "drafts now receives its messages in Comfy Desktop" {
		t.Fatalf("Activity: %q", moved)
	}
	if strings.ContainsAny(moved[0], "\r\n") {
		t.Fatalf("Activity line holds a line break: %q", moved[0])
	}
}

// A path change under the same signer is the same host: its right to answer
// moves to the new path, and the host asks nothing.
func TestSameSignerHostMoveKeepsAnswering(t *testing.T) {
	run, policy := receiverPathRun(t)
	ctx, f := run.ctx, run.f
	before := agentHostPath
	proven := agentHostProven
	agentHostPath = func(declared string) (string, bool) { return declared, true }
	agentHostProven = func(context.Context, string, *registrationwire.AgentHost) bool { return true }
	t.Cleanup(func() { agentHostPath, agentHostProven = before, proven })
	if err := policy.Set(f.lemonade, rights.MetaAnswerAction, rights.MetaScopeApps, true); err != nil {
		t.Fatal(err)
	}
	f.a.rights.agentHostCarried(ctx, agentHostCarry{name: "drafts", before: testAgentHost("s", "f", f.lemonade.Program), after: testAgentHost("s", "f", f.comfy.Program)})
	got := policy.ReadRule(f.comfy, rights.MetaAnswerAction, rights.MetaScopeApps)
	if got.Outcome != rwire.RuleReadOutcomeFound || got.Record == nil || !got.Record.Rule.Permit {
		t.Fatalf("the moved host lost its right to answer: %+v", got)
	}
	if old := policy.ReadRule(f.lemonade, rights.MetaAnswerAction, rights.MetaScopeApps); old.Outcome == rwire.RuleReadOutcomeFound {
		t.Fatalf("the earlier path kept its right to answer: %+v", old)
	}
	if open := f.a.book.List(true); len(open) != 0 {
		t.Fatal("the move asked the person", open[0].Key)
	}
}

// A path change that declares the same signer moves nothing until the image
// at the new path proves that signer: the new path asks at its first
// answering attempt.
func TestSameSignerHostMoveToAnUnprovenImageAsks(t *testing.T) {
	run, policy := receiverPathRun(t)
	ctx, f := run.ctx, run.f
	before := agentHostPath
	agentHostPath = func(declared string) (string, bool) { return declared, true }
	t.Cleanup(func() { agentHostPath = before })
	if err := policy.Set(f.lemonade, rights.MetaAnswerAction, rights.MetaScopeApps, true); err != nil {
		t.Fatal(err)
	}
	f.a.rights.agentHostCarried(ctx, agentHostCarry{name: "drafts", before: testAgentHost("s", "f", f.lemonade.Program), after: testAgentHost("s", "f", f.comfy.Program)})
	if got := policy.ReadRule(f.comfy, rights.MetaAnswerAction, rights.MetaScopeApps); got.Outcome == rwire.RuleReadOutcomeFound {
		t.Fatalf("an unproven image gained the right to answer: %+v", got)
	}
	if got := policy.ReadRule(f.lemonade, rights.MetaAnswerAction, rights.MetaScopeApps); got.Record == nil || !got.Record.Rule.Permit {
		t.Fatalf("the proven host lost its right to answer: %+v", got)
	}
}

// An Activity line names an app on one line with no control characters.
func TestActivityTitleIsOneLine(t *testing.T) {
	if got := activityTitle("Old\nApp\x07 "); got != "Old App" {
		t.Errorf("activity title: %q", got)
	}
}

// A registration whose call ends right after its commit still carries the
// right to answer: another signer's earlier host loses it, and a moved
// host's earlier path gives it up.
func TestAgentHostCarryOutlivesTheRegisteringCall(t *testing.T) {
	run, policy := receiverPathRun(t)
	f := run.f
	before, proven := agentHostPath, agentHostProven
	agentHostPath = func(declared string) (string, bool) { return declared, true }
	agentHostProven = func(context.Context, string, *registrationwire.AgentHost) bool { return true }
	t.Cleanup(func() { agentHostPath, agentHostProven = before, proven })
	ended, end := context.WithCancel(run.ctx)
	end()
	answers := func(s rwire.Subject) bool {
		got := policy.ReadRule(s, rights.MetaAnswerAction, rights.MetaScopeApps)
		return got.Outcome == rwire.RuleReadOutcomeFound && got.Record != nil && got.Record.Rule.Permit
	}
	if err := policy.Set(f.lemonade, rights.MetaAnswerAction, rights.MetaScopeApps, true); err != nil {
		t.Fatal(err)
	}
	f.a.rights.agentHostCarried(ended, agentHostCarry{name: "drafts", before: testAgentHost("s", "f", f.lemonade.Program), after: testAgentHost("t", "f", f.lemonade.Program)})
	if answers(f.lemonade) {
		t.Fatal("another signer's earlier host kept its right to answer after the call ended")
	}
	if err := policy.Set(f.lemonade, rights.MetaAnswerAction, rights.MetaScopeApps, true); err != nil {
		t.Fatal(err)
	}
	f.a.rights.agentHostCarried(ended, agentHostCarry{name: "drafts", before: testAgentHost("s", "f", f.lemonade.Program), after: testAgentHost("s", "f", f.comfy.Program)})
	if !answers(f.comfy) || answers(f.lemonade) {
		t.Fatalf("after the move: new path answers %t, earlier path answers %t", answers(f.comfy), answers(f.lemonade))
	}
}

// A host move under the same signer gives every rule that names the host at
// its earlier path as the resource, permits and blocks, to the host at its
// new path.
func TestSameSignerHostMoveCarriesRulesThatNameTheHost(t *testing.T) {
	run, policy := receiverPathRun(t)
	ctx, f := run.ctx, run.f
	before, proven := agentHostPath, agentHostProven
	agentHostPath = func(declared string) (string, bool) { return declared, true }
	agentHostProven = func(context.Context, string, *registrationwire.AgentHost) bool { return true }
	t.Cleanup(func() { agentHostPath, agentHostProven = before, proven })
	if err := policy.Set(f.lemonade, rights.MetaAnswerAction, rights.MetaScopeApps, true); err != nil {
		t.Fatal(err)
	}
	if err := policy.Set(f.panel, grants.ApplicationReceiveAction, "app:"+f.lemonade.Program, true); err != nil {
		t.Fatal(err)
	}
	if err := policy.Set(f.comfy, grants.ApplicationReceiveAction, "app:"+f.lemonade.Program, false); err != nil {
		t.Fatal(err)
	}
	// A rule by the registered name holds over versions: the name stays.
	if err := policy.RegisterAction(grants.ApplicationMessageAction); err != nil {
		t.Fatal(err)
	}
	if err := policy.Set(f.panel, grants.ApplicationMessageAction, "app:drafts", true); err != nil {
		t.Fatal(err)
	}
	f.a.rights.agentHostCarried(ctx, agentHostCarry{name: "drafts", before: testAgentHost("s", "f", f.lemonade.Program), after: testAgentHost("s", "f", f.comfy.Program)})
	if got := policy.ReadRule(f.panel, grants.ApplicationMessageAction, "app:drafts"); got.Outcome != rwire.RuleReadOutcomeFound || got.Record == nil || !got.Record.Rule.Permit {
		t.Fatalf("the rule by the registered name did not hold: %+v", got)
	}
	for _, c := range []struct {
		who    rwire.Subject
		permit bool
	}{{f.panel, true}, {f.comfy, false}} {
		got := policy.ReadRule(c.who, grants.ApplicationReceiveAction, "app:"+f.comfy.Program)
		if got.Outcome != rwire.RuleReadOutcomeFound || got.Record == nil || got.Record.Rule.Permit != c.permit {
			t.Fatalf("the rule of %s that names the host did not follow it: %+v", c.who.Program, got)
		}
	}
	if open := f.a.book.List(true); len(open) != 0 {
		t.Fatal("the move asked the person", open[0].Key)
	}
}

// Rules that name the host's earlier path carry to its new path also when
// the earlier path held no right to answer.
func TestSameSignerHostMoveCarriesRulesWithoutAnswering(t *testing.T) {
	run, policy := receiverPathRun(t)
	ctx, f := run.ctx, run.f
	before := agentHostPath
	proven := agentHostProven
	agentHostPath = func(declared string) (string, bool) { return declared, true }
	agentHostProven = func(context.Context, string, *registrationwire.AgentHost) bool { return true }
	t.Cleanup(func() { agentHostPath, agentHostProven = before, proven })
	const action = "oa.test/open"
	if err := policy.RegisterAction(action); err != nil {
		t.Fatal(err)
	}
	if err := policy.Set(f.comfy, action, "program:"+f.lemonade.Program, true); err != nil {
		t.Fatal(err)
	}
	f.a.rights.agentHostCarried(ctx, agentHostCarry{name: "drafts", before: testAgentHost("s", "f", f.lemonade.Program), after: testAgentHost("s", "f", f.comfy.Program)})
	got := policy.ReadRule(f.comfy, action, "program:"+f.comfy.Program)
	if got.Outcome != rwire.RuleReadOutcomeFound || got.Record == nil || !got.Record.Rule.Permit {
		t.Fatalf("the rule naming the earlier path did not carry: %+v", got)
	}
}
