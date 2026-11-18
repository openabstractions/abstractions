//go:build windows

package main

import (
	"errors"
	"path/filepath"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstraction-facade/go/grants"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// allowFullTools sends a note from the sender inbox to the receiving chat,
// asks for full tools on that sender inbox and gives the person's Allow.
func allowFullTools(t *testing.T, r *fullToolsRun, inbox string) string {
	t.Helper()
	si, sender := messagesStateOpen(t, r.f, r.f.reader, "native-agent", inbox)
	if note, err := sender.Send(si, inbox, messagesStateRequest(r.f, "review-note-"+inbox[:12], msg.KindNote)); err != nil || note.Outcome != msg.OutcomeSent {
		t.Fatal(note, err)
	}
	pending := r.request(t, inbox, true)
	if pending.Outcome != msg.FullToolsOutcomePending {
		t.Fatal(pending)
	}
	return pending.Question
}

func giveAllow(t *testing.T, r *fullToolsRun, id string) {
	t.Helper()
	answer(t, r.f.run.f, id, "allow")
	snapshot, err := r.f.run.f.a.rights.policy.OperatorSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if edit, err := r.f.run.f.a.applyOperatorAllow(r.f.run.ctx, r.f.run.f.panel, snapshot.Revision, id, func() error { return nil }); err != nil {
		t.Fatal(edit, err)
	}
}

// The rule a real Allow writes names the sender's inbox, the chat's
// chatContextName, which is the context the thread records. Retiring that
// inbox removes that rule.
func TestReviewFullToolsRuleOnTheSenderInboxGoesWhenItsChatRetires(t *testing.T) {
	r := fullToolsRuntime(t)
	store := r.f.other.host.messages
	store.chatRetired = r.f.run.f.a.rights.forgetFullToolsChat
	account := r.f.otherSubject.Account
	inbox := store.chatContextName(account, "app:native-agent", "vendor-chat-1")
	giveAllow(t, r, allowFullTools(t, r, inbox))
	subject := rwire.Subject{Account: account, Program: r.f.otherProgram}
	resource := grants.MessageFullToolsChatResource("native-agent", inbox)
	policy := r.f.run.f.a.rights.policy
	if got := policy.ReadRule(subject, grants.ApplicationMessageFullToolsAction, resource); got.Outcome != rwire.RuleReadOutcomeFound {
		t.Fatal("the Allow wrote no rule on the sender inbox", resource)
	}
	if err := store.retireChatQueue(t.Context(), account, "app:native-agent", inbox, msg.UndeliveredReasonContextClosed, store.messageCanonicalChatRequest(t.Context())); err != nil {
		t.Fatal(err)
	}
	if got := policy.ReadRule(subject, grants.ApplicationMessageFullToolsAction, resource); got.Outcome == rwire.RuleReadOutcomeFound {
		t.Fatal("the retired chat's rule stayed")
	}
}

// A revoke that fails at retirement (or a stop between the queue's
// retirement and the revoke) is tried again at the next start.
func TestReviewRetiredChatRuleGoesAfterAFailedRevoke(t *testing.T) {
	r := fullToolsRuntime(t)
	store := r.f.other.host.messages
	rights := r.f.run.f.a.rights
	store.chatRetired = rights.forgetFullToolsChat
	rights.fullTools = &fullToolsRemovals{record: &appliedEffects{path: filepath.Join(t.TempDir(), "full-tools-removals.json")}}
	account := r.f.otherSubject.Account
	inbox := store.chatContextName(account, "app:native-agent", "vendor-chat-2")
	subject := rwire.Subject{Account: account, Program: r.f.otherProgram}
	resource := grants.MessageFullToolsChatResource("native-agent", inbox)
	if err := rights.policy.Set(subject, grants.ApplicationMessageFullToolsAction, resource, true); err != nil {
		t.Fatal(err)
	}
	saved := revokeFullToolsRule
	revokeFullToolsRule = func(*runtimeRights, rwire.Subject, string, string) error { return errors.New("revoke failed") }
	t.Cleanup(func() { revokeFullToolsRule = saved })
	if err := store.retireChatQueue(t.Context(), account, "app:native-agent", inbox, msg.UndeliveredReasonContextClosed, store.messageCanonicalChatRequest(t.Context())); err != nil {
		t.Fatal(err)
	}
	revokeFullToolsRule = saved
	// The next start: the start hook runs the recorded removals again.
	rights.fullTools.load()
	rights.retryFullToolsRemovals()
	if got := rights.policy.ReadRule(subject, grants.ApplicationMessageFullToolsAction, resource); got.Outcome == rwire.RuleReadOutcomeFound {
		t.Fatal("the retired chat's rule outlived a failed revoke and a restart")
	}
}

// A question still open when its sender app is removed is withdrawn with it,
// and an Allow already given before the removal writes no rule: a later app
// could take the name.
func TestReviewAllowAfterSenderRemovalWritesNoRule(t *testing.T) {
	r := fullToolsRuntime(t)
	rights := r.f.run.f.a.rights
	subject := rwire.Subject{Account: r.f.otherSubject.Account, Program: r.f.otherProgram}
	noRule := func(why string) {
		t.Helper()
		if got := rights.policy.ReadRule(subject, grants.ApplicationMessageFullToolsAction, "app:native-agent/chat/source"); got.Outcome == rwire.RuleReadOutcomeFound {
			t.Fatal(why)
		}
	}
	r.note(t, "review-removed-sender")
	pending := r.request(t, "source", true)
	if pending.Outcome != msg.FullToolsOutcomePending {
		t.Fatal(pending)
	}
	// The question is open when the sender is removed: it is withdrawn.
	rights.forgetFullToolsFrom("native-agent")
	if _, outcome, err := r.f.run.f.a.book.AnswerApplication(pending.Question, "allow"); err == nil && outcome == "answered" {
		t.Fatal("the removed sender's open question could still be answered")
	}
	noRule("an Allow on a withdrawn question wrote a rule")

	// The answer is on its way when the sender is removed: the save that
	// follows writes nothing for an unregistered sender.
	r.note(t, "review-removed-sender-2")
	pending = r.request(t, "source", true)
	if pending.Outcome != msg.FullToolsOutcomePending {
		t.Fatal(pending)
	}
	answer(t, r.f.run.f, pending.Question, "allow")
	rights.fullToolsSenderRegistered = func(name string) bool { return name != "native-agent" }
	rights.forgetFullToolsFrom("native-agent")
	snapshot, err := rights.policy.OperatorSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	_, _ = r.f.run.f.a.applyOperatorAllow(r.f.run.ctx, r.f.run.f.panel, snapshot.Revision, pending.Question, func() error { return nil })
	noRule("an Allow answered before the sender's removal wrote a rule naming the removed sender")
}

// While a removed sender's rules are still listed for removal, the Rights
// decision the gateway reads (decideFullTools on app:<sender>) counts none.
func TestReviewPendingRemovalCountsForNothingInTheRightsDecision(t *testing.T) {
	r := fullToolsRuntime(t)
	rights := r.f.run.f.a.rights
	rights.fullTools = &fullToolsRemovals{record: &appliedEffects{path: filepath.Join(t.TempDir(), "full-tools-removals.json")}}
	subject := rwire.Subject{Account: r.f.otherSubject.Account, Program: r.f.otherProgram}
	if err := rights.policy.Set(subject, grants.ApplicationMessageFullToolsAction, "app:native-agent", true); err != nil {
		t.Fatal(err)
	}
	saved := revokeFullToolsRule
	revokeFullToolsRule = func(*runtimeRights, rwire.Subject, string, string) error { return errors.New("revoke failed") }
	t.Cleanup(func() { revokeFullToolsRule = saved })
	rights.forgetFullToolsFrom("native-agent")
	if !rights.fullToolsRemovalPending("native-agent") {
		t.Fatal("the failed removal is not listed")
	}
	if got := rights.decide(t.Context(), subject, grants.ApplicationMessageFullToolsAction, "app:native-agent").Outcome; got == rwire.DecisionOutcomePermitted {
		t.Fatal("a rule listed for removal still permits in the Rights decision")
	}
}

// Removing the receiving app ends its full-tools yes.
func TestReviewReceiverRemovalRemovesItsFullToolsRules(t *testing.T) {
	run := newSelfRegisteredRunWith(t, true)
	ctx, d, f := run.ctx, run.d, run.f
	policy := f.a.rights.policy
	catalog, err := grants.SelectorPermissionDefinitions(grants.SelectorServices{})
	if err != nil {
		t.Fatal(err)
	}
	policy.Definitions = catalog
	for _, action := range []string{grants.ApplicationReceiveAction, grants.ApplicationMessageFullToolsAction} {
		if err := policy.RegisterAction(action); err != nil {
			t.Fatal(err)
		}
	}
	d.receiveReleased = f.a.rights.releaseReceiveName
	if r := d.register(ctx, f.comfy, wire.ApplicationDescriptor{Name: "notes", Program: f.comfy.Program, Title: "Notes", StartGuidance: "Open"}); r.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal(r)
	}
	resource := grants.MessageFullToolsChatResource("other", "chat-1")
	if err := policy.Set(f.comfy, grants.ApplicationMessageFullToolsAction, resource, true); err != nil {
		t.Fatal(err)
	}
	if r := d.remove(ctx, f.panel, "notes"); r.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal(r)
	}
	if got := policy.ReadRule(f.comfy, grants.ApplicationMessageFullToolsAction, resource); got.Outcome == rwire.RuleReadOutcomeFound {
		t.Fatal("the removed receiving app kept its full-tools rule")
	}
}

// An installer that updates the receiving app registers it again under its
// name; that is no removal, and the person's full-tools yes stays.
func TestFullToolsRuleSurvivesAnUpdateOfTheReceivingApp(t *testing.T) {
	run := newSelfRegisteredRunWith(t, true)
	ctx, d, f := run.ctx, run.d, run.f
	policy := f.a.rights.policy
	catalog, err := grants.SelectorPermissionDefinitions(grants.SelectorServices{})
	if err != nil {
		t.Fatal(err)
	}
	policy.Definitions = catalog
	for _, action := range []string{grants.ApplicationReceiveAction, grants.ApplicationMessageFullToolsAction} {
		if err := policy.RegisterAction(action); err != nil {
			t.Fatal(err)
		}
	}
	d.receiveReleased = f.a.rights.releaseReceiveName
	if r := d.register(ctx, f.comfy, wire.ApplicationDescriptor{Name: "notes", Program: f.comfy.Program, Title: "Notes", StartGuidance: "Open"}); r.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal(r)
	}
	resource := grants.MessageFullToolsChatResource("other", "chat-1")
	if err := policy.Set(f.comfy, grants.ApplicationMessageFullToolsAction, resource, true); err != nil {
		t.Fatal(err)
	}
	if r := d.register(ctx, f.comfy, wire.ApplicationDescriptor{Name: "notes", Program: f.comfy.Program, Title: "Notes 2", StartGuidance: "Open the new version"}); r.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal("the update was not applied", r)
	}
	if got := policy.ReadRule(f.comfy, grants.ApplicationMessageFullToolsAction, resource); got.Outcome != rwire.RuleReadOutcomeFound {
		t.Fatal("an update of the receiving app removed its full-tools rule")
	}
}

// A removed receiving app's rule whose revoke fails is listed and goes at
// the next start.
func TestReceiverRuleGoesAfterAFailedRevoke(t *testing.T) {
	r := fullToolsRuntime(t)
	rights := r.f.run.f.a.rights
	rights.fullTools = &fullToolsRemovals{record: &appliedEffects{path: filepath.Join(t.TempDir(), "full-tools-removals.json")}}
	subject := rwire.Subject{Account: r.f.otherSubject.Account, Program: r.f.otherProgram}
	resource := grants.MessageFullToolsChatResource("native-agent", "source")
	if err := rights.policy.Set(subject, grants.ApplicationMessageFullToolsAction, resource, true); err != nil {
		t.Fatal(err)
	}
	saved := revokeFullToolsRule
	revokeFullToolsRule = func(*runtimeRights, rwire.Subject, string, string) error { return errors.New("revoke failed") }
	t.Cleanup(func() { revokeFullToolsRule = saved })
	rights.forgetFullToolsOf(subject.Program)
	revokeFullToolsRule = saved
	// The next start reads the recorded removals and runs them again.
	restarted := &fullToolsRemovals{record: rights.fullTools.record}
	rights.fullTools = restarted
	rights.fullTools.load()
	rights.retryFullToolsRemovals()
	if got := rights.policy.ReadRule(subject, grants.ApplicationMessageFullToolsAction, resource); got.Outcome == rwire.RuleReadOutcomeFound {
		t.Fatal("the removed receiving app's rule outlived a failed revoke and a restart")
	}
}

// The gateway's decideFullTools reads the served Rights decision, which is
// the DecisionPolicy itself (host.Options.RightsPolicy): a rule listed for
// removal counts for nothing there too.
func TestReviewPendingRemovalCountsForNothingInTheServedDecision(t *testing.T) {
	r := fullToolsRuntime(t)
	rights := r.f.run.f.a.rights
	rights.fullTools = &fullToolsRemovals{record: &appliedEffects{path: filepath.Join(t.TempDir(), "full-tools-removals.json")}}
	subject := rwire.Subject{Account: r.f.otherSubject.Account, Program: r.f.otherProgram}
	if err := rights.policy.Set(subject, grants.ApplicationMessageFullToolsAction, "app:native-agent", true); err != nil {
		t.Fatal(err)
	}
	saved := revokeFullToolsRule
	revokeFullToolsRule = func(*runtimeRights, rwire.Subject, string, string) error { return errors.New("revoke failed") }
	t.Cleanup(func() { revokeFullToolsRule = saved })
	rights.forgetFullToolsFrom("native-agent")
	if !rights.fullToolsRemovalPending("native-agent") {
		t.Fatal("the failed removal is not listed")
	}
	if got := rights.policy.Decide(subject, grants.ApplicationMessageFullToolsAction, "app:native-agent").Outcome; got == rwire.DecisionOutcomePermitted {
		t.Fatal("a rule listed for removal still permits in the served Rights decision the gateway reads")
	}
}
