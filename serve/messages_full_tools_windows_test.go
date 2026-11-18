//go:build windows

package main

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstraction-facade/go/grants"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// fullToolsRun is the real runtime asks, Rights and message store, with a
// sender chat "source" of native-agent and a receiving chat "target" of
// other-agent run from its own image.
type fullToolsRun struct {
	f                *messagesObserveRun
	sender, receiver *msg.MessagesClient
	si, ri           string
}

func fullToolsRuntime(t *testing.T) *fullToolsRun {
	t.Helper()
	f := messagesObserveFixture(t)
	catalog, err := grants.SelectorPermissionDefinitions(grants.SelectorServices{})
	if err != nil {
		t.Fatal(err)
	}
	f.run.f.a.rights.policy.Definitions = catalog
	if err := f.run.f.a.rights.policy.RegisterAction(grants.ApplicationMessageFullToolsAction); err != nil {
		t.Fatal(err)
	}
	f.other.host.messageNotices = f.run.f.a
	f.other.host.ctx = f.run.ctx
	si, sender := messagesStateOpen(t, f, f.reader, "native-agent", "source")
	ri, receiver := messagesStateOpen(t, f, f.other, "other-agent", "target")
	return &fullToolsRun{f: f, sender: sender, receiver: receiver, si: si, ri: ri}
}

func (r *fullToolsRun) note(t *testing.T, id string) {
	t.Helper()
	if note, err := r.sender.Send(r.si, "source", messagesStateRequest(r.f, id, msg.KindNote)); err != nil || note.Outcome != msg.OutcomeSent {
		t.Fatal(note, err)
	}
}

func (r *fullToolsRun) request(t *testing.T, senderChat string, ask bool) msg.FullToolsResult {
	t.Helper()
	out, err := r.receiver.RequestFullTools(r.ri, "target", msg.FullToolsRequest{Sender: "app:native-agent", SenderContext: senderChat, Ask: ask})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func (r *fullToolsRun) question(t *testing.T, id string) asks.Record {
	t.Helper()
	record, found, err := r.f.run.f.a.book.ApplicationRecord(id)
	if err != nil || !found {
		t.Fatal("question", id, found, err)
	}
	return record
}

// Only the native owner of the receiving chat asks, only about a sender chat
// whose message reached it, and the question is its own program's ordinary
// first-use question on that sender chat: no request field and no other
// program can make another app its requester.
func TestFullToolsQuestionNamesTheReceivingApp(t *testing.T) {
	r := fullToolsRuntime(t)
	if out := r.request(t, "source", true); out.Outcome != msg.FullToolsOutcomeForbidden {
		t.Fatal("a question without a thread", out)
	}
	r.note(t, "full-tools-note")
	pending := r.request(t, "source", true)
	if pending.Outcome != msg.FullToolsOutcomePending || pending.Question == "" {
		t.Fatal("the receiving chat's request", pending)
	}
	record := r.question(t, pending.Question)
	if record.Key != asks.FirstUseKey {
		t.Fatalf("question key %q", record.Key)
	}
	if record.Permission == nil || len(record.Permission.Targets) != 1 {
		t.Fatalf("permission %+v", record.Permission)
	}
	target := record.Permission.Targets[0]
	if target.Program != r.f.otherProgram || target.Action != grants.ApplicationMessageFullToolsAction || target.Resource != "app:native-agent/chat/source" {
		t.Fatalf("target %+v", target)
	}
	// The sender's own connection cannot ask in the receiver's name.
	if out, err := r.sender.RequestFullTools(r.ri, "target", msg.FullToolsRequest{Sender: "app:native-agent", SenderContext: "source", Ask: true}); err != nil || out.Outcome != msg.FullToolsOutcomeForbidden {
		t.Fatal("the sender asked for the receiver", out, err)
	}
	if out := r.request(t, "other-chat", true); out.Outcome != msg.FullToolsOutcomeForbidden {
		t.Fatal("a question for a chat with no thread", out)
	}
}

// The person's Allow is a Rights rule: it outlives the inboxes closing and
// opening again, a failed model call and a new store over the same state,
// and the next call reads it with no question.
func TestFullToolsAllowSurvivesFailedModelCallAndReopenedInboxes(t *testing.T) {
	r := fullToolsRuntime(t)
	r.note(t, "full-tools-note")
	pending := r.request(t, "source", true)
	if pending.Outcome != msg.FullToolsOutcomePending {
		t.Fatal(pending)
	}
	// The person's Allow in the popup, through the Panel's path.
	answer(t, r.f.run.f, pending.Question, "allow")
	snapshot, err := r.f.run.f.a.rights.policy.OperatorSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if edit, err := r.f.run.f.a.applyOperatorAllow(r.f.run.ctx, r.f.run.f.panel, snapshot.Revision, pending.Question, func() error { return nil }); err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatal("the person's Allow", edit, err)
	}
	subject := rwire.Subject{Account: r.f.otherSubject.Account, Program: r.f.otherProgram}
	if got := r.f.run.f.a.rights.decide(t.Context(), subject, grants.ApplicationMessageFullToolsAction, "app:native-agent/chat/source").Outcome; got != rwire.DecisionOutcomePermitted {
		t.Fatal("the Allow wrote no rule", got)
	}
	if record := r.question(t, pending.Question); record.Option == "" {
		t.Fatal("the question is still open")
	}
	// The receiving app starts again: a new connection opens the same chat.
	ri, receiver := messagesStateOpen(t, r.f, r.f.other, "other-agent", "target")
	r.ri, r.receiver = ri, receiver
	if out := r.request(t, "source", false); out.Outcome != msg.FullToolsOutcomeAllowed {
		t.Fatal("the Allow did not survive the inbox opening again", out)
	}
	// OpenAbstractions starts again: a new store over the same state.
	store, err := openMessageStore(r.f.run.state, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	r.f.other.host.messages = store
	if out := r.request(t, "source", false); out.Outcome != msg.FullToolsOutcomeAllowed {
		t.Fatal("the Allow did not survive a restart", out)
	}
	if err := r.f.run.f.a.rights.policy.Set(subject, grants.ApplicationMessageFullToolsAction, "app:native-agent/chat/source", false); err != nil {
		t.Fatal(err)
	}
	if out := r.request(t, "source", false); out.Outcome != msg.FullToolsOutcomeNotAllowed {
		t.Fatal("a turned-off rule still allowed", out)
	}
}

// Two receiving chats that ask at once for the same sender chat join one
// question; asking again keeps it.
func TestFullToolsTwoChatsAskingAtOnceGetTheirQuestion(t *testing.T) {
	r := fullToolsRuntime(t)
	r.note(t, "full-tools-note")
	results := make(chan msg.FullToolsResult, 2)
	for range 2 {
		go func() {
			out, err := r.receiver.RequestFullTools(r.ri, "target", msg.FullToolsRequest{Sender: "app:native-agent", SenderContext: "source", Ask: true})
			if err != nil {
				t.Error(err)
			}
			results <- out
		}()
	}
	first, second := <-results, <-results
	if first.Outcome != msg.FullToolsOutcomePending || first.Question == "" || first.Question != second.Question {
		t.Fatal("two calls for one sender chat", first, second)
	}
	if records, _, err := r.f.run.f.a.book.ApplicationHistory(); err != nil || len(records) == 0 {
		t.Fatal(records, err)
	}
}

// Work from two sender chats raises two questions with two ids, each given
// only to the chat whose permission it asks for.
func TestFullToolsTwoSenderChatsTwoQuestions(t *testing.T) {
	r := fullToolsRuntime(t)
	r.note(t, "full-tools-note-1")
	first := r.request(t, "source", true)
	si, sender := messagesStateOpen(t, r.f, r.f.reader, "native-agent", "source2")
	if note, err := sender.Send(si, "source2", messagesStateRequest(r.f, "full-tools-note-2", msg.KindNote)); err != nil || note.Outcome != msg.OutcomeSent {
		t.Fatal(note, err)
	}
	second := r.request(t, "source2", true)
	if first.Outcome != msg.FullToolsOutcomePending || second.Outcome != msg.FullToolsOutcomePending || first.Question == "" || first.Question == second.Question {
		t.Fatal("two sender chats", first, second)
	}
	if got := r.question(t, second.Question).Permission.Targets[0].Resource; got != "app:native-agent/chat/source2" {
		t.Fatal(got)
	}
}

// A sender chat that retires takes its full-tools rule with it; a rule on
// another chat of the same app, and the same chat of another app, stay.
func TestFullToolsRuleGoesWithItsRetiredChat(t *testing.T) {
	r := fullToolsRuntime(t)
	policy := r.f.run.f.a.rights.policy
	store := r.f.other.host.messages
	store.chatRetired = r.f.run.f.a.rights.forgetFullToolsChat
	subject := rwire.Subject{Account: r.f.otherSubject.Account, Program: r.f.otherProgram}
	gone := grants.MessageFullToolsChatResource("native-agent", "source")
	kept := []string{grants.MessageFullToolsChatResource("native-agent", "later"), grants.MessageFullToolsChatResource("other-agent", "source")}
	for _, resource := range append(kept, gone) {
		if err := policy.Set(subject, grants.ApplicationMessageFullToolsAction, resource, true); err != nil {
			t.Fatal(err)
		}
	}
	name := "source"
	if err := store.retireChatQueue(t.Context(), subject.Account, "app:native-agent", name, msg.UndeliveredReasonContextClosed, store.messageCanonicalChatRequest(t.Context())); err != nil {
		t.Fatal(err)
	}
	if got := policy.ReadRule(subject, grants.ApplicationMessageFullToolsAction, gone); got.Outcome == rwire.RuleReadOutcomeFound {
		t.Fatal("the retired chat's rule stayed")
	}
	for _, resource := range kept {
		if got := policy.ReadRule(subject, grants.ApplicationMessageFullToolsAction, resource); got.Outcome != rwire.RuleReadOutcomeFound {
			t.Fatal("a rule of a chat that did not retire went", resource)
		}
	}
}

// After a lost removals record and before a sweep has run, a full-tools
// request with Ask is unavailable and asks nothing; it asks for the sweep.
// After the sweep the same request asks as before.
func TestFullToolsRequestWaitsForTheSweepAfterALostRecord(t *testing.T) {
	r := fullToolsRuntime(t)
	r.note(t, "full-tools-note")
	rights := r.f.run.f.a.rights
	rights.fullTools = newFullToolsRemovals(filepath.Join(t.TempDir(), "full-tools-removals.json"), nil)
	rights.fullTools.mu.Lock()
	rights.fullTools.lost = true
	rights.fullTools.mu.Unlock()
	asked := 0
	rights.fullToolsSweep = func(context.Context) { asked++ }
	if out := r.request(t, "source", true); out.Outcome != msg.FullToolsOutcomeUnavailable || out.Question != "" {
		t.Fatal("a request before the sweep", out)
	}
	// A wake in that time is tried again: it does not start a turn with the
	// host's tools limited.
	host := &applicationsHost{messageRights: rights}
	if on, err := host.decideIntegrationWake(t.Context(), &messageRecord{}, "other-agent", "", applicationMessageStartRequest{}); on || err == nil {
		t.Fatal("a wake before the sweep was decided", on, err)
	}
	if asked != 2 {
		t.Fatalf("the request and the wake asked for %d sweeps", asked)
	}
	rights.fullToolsSweep = func(context.Context) { rights.fullTools.swept(nil) }
	if out := r.request(t, "source", true); out.Outcome != msg.FullToolsOutcomePending || out.Question == "" {
		t.Fatal("the request after the sweep", out)
	}
}
