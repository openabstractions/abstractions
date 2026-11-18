//go:build windows

package main

import (
	"context"
	"path/filepath"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	askswire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
)

// Live chats through the runtime's own inbox rows, signed pins and leases:
// of two open chats the person allowed, the one that last sent the asking
// chat a message is told of the approval, once.
func TestApprovalWakesTheChatThatLastSentOverLiveChats(t *testing.T) {
	exe := testProgram(t)
	// Each app has its own program, and neither is the runtime's own.
	images := t.TempDir()
	answeringImage, askingImage := filepath.Join(images, "native-agent.exe"), filepath.Join(images, "asking-agent.exe")
	copyAgentImage(t, exe, answeringImage)
	copyAgentImage(t, exe, askingImage)
	run, _ := messages1608FixtureImage(t, answeringImage)
	enrollNativeAgent(t, run, "asking-agent", askingImage)
	a := run.f.a
	a.rights.applications = run.d
	if err := a.rights.policy.RegisterAction(grants.ApplicationMessageFullToolsAction); err != nil {
		t.Fatal(err)
	}
	run.d.roleDecode = func([]byte, string) (bool, error) { return false, nil }
	if err := run.d.attachApplicationV3(run.ctx, registration1459Decoder); err != nil {
		t.Fatal(err)
	}
	if _, err := a.rights.policy.PrepareMetaHolderContext(run.ctx); err != nil {
		t.Fatal(err)
	}
	store := &messageStore{dir: t.TempDir()}
	a.rights.messageThreads = store.threads
	charged := map[string]int{}
	a.rights.approvalWake = func(_ context.Context, application, _ string, wake approvalWakeRow) bool {
		charged[application+"/"+wake.ID]++
		return true
	}
	openLiveChat(t, run, "asking-agent", "ask", askingImage)
	early := openLiveChat(t, run, "native-agent", "early", answeringImage)
	late := openLiveChat(t, run, "native-agent", "late", answeringImage)
	openLiveChat(t, run, "asking-agent", "sibling", askingImage)
	row := func(application, contextName string) nativeInbox {
		t.Helper()
		r, ok := run.d.openChat(run.ctx, run.f.answerer.Account, application, contextName)
		if !ok {
			t.Fatal("no live chat", application, contextName)
		}
		return r
	}
	asking := row("asking-agent", "ask")
	account := asking.subject.Account
	send := func(from nativeInbox, at int64) {
		t.Helper()
		if err := store.noteThread(run.ctx, account, messageChat{Program: "app:" + from.application, Context: from.context}, messageChat{Program: "app:asking-agent", Context: "ask"}, at); err != nil {
			t.Fatal(err)
		}
	}
	send(row("native-agent", "early"), 10)
	send(row("native-agent", "late"), 20)
	send(row("asking-agent", "sibling"), 30)
	// The asking chat's own message to a chat chooses nobody.
	if err := store.noteThread(run.ctx, account, messageChat{Program: "app:asking-agent", Context: "ask"}, messageChat{Program: "app:native-agent", Context: "early"}, 40); err != nil {
		t.Fatal(err)
	}
	// An app whose turn start OpenAbstractions does not prove is never
	// asked about, even with the person's pair question still open.
	if _, _, ok := a.wakeCandidate(run.ctx, asking, "ask", true); ok {
		t.Fatal("a third app was chosen to answer")
	}
	answerer := approvalAnswerer
	approvalAnswerer = func(_ context.Context, _ *applicationDirectory, application string) bool { return application == "native-agent" }
	t.Cleanup(func() { approvalAnswerer = answerer })
	if _, _, ok := a.wakeCandidate(run.ctx, asking, "ask", false); ok {
		t.Fatal("a chat without the person's pair rule was told")
	}
	if got, _, ok := a.wakeCandidate(run.ctx, asking, "ask", true); !ok || got.context != "late" {
		t.Fatal("the pair question is about the wrong chat", got.context, ok)
	}
	if err := a.rights.policy.Set(row("native-agent", "late").subject, asks.AnswerAction, "app:asking-agent", true); err != nil {
		t.Fatal(err)
	}
	c := asks.ChoiceCandidate{Record: askswire.ChoiceRecord{ID: "approval-1"}, AskerProgram: identity.NormalizeSubjectProgram(askingImage),
		Action: &askswire.ActionApproval{Context: "ask"}}
	wakes := func(call *listen.FramedCall, contextName string) bool {
		t.Helper()
		peer, err := call.Peer()
		if err != nil {
			t.Fatal(err)
		}
		wake, err := a.authorizeActionAnswerer(run.ctx, peer, contextName, c, true)
		if err != nil {
			t.Fatal(contextName, err)
		}
		return wake
	}
	for range 2 {
		if !wakes(late, "late") || wakes(early, "early") {
			t.Fatal("the later sender must be the one told")
		}
	}
	if charged["native-agent/approval-1"] != 1 || len(charged) != 1 {
		t.Fatal("one approval is charged once", charged)
	}
	if !run.d.approvalOffers.offered("native-agent", "late", "approval-1") || run.d.approvalOffers.offered("native-agent", "early", "approval-1") {
		t.Fatal("the offer was not recorded for the told chat only")
	}
	// Another account's chat of the same app and name is no candidate.
	if _, ok := run.d.openChat(run.ctx, "S-1-5-21-0-0-0-4242", "native-agent", "late"); ok {
		t.Fatal("another account's chat read as open")
	}
	// A told chat that another agent's message woke passes the wake on.
	if err := a.rights.policy.Set(row("native-agent", "early").subject, asks.AnswerAction, "app:asking-agent", true); err != nil {
		t.Fatal(err)
	}
	run.d.messageWakes.turn("native-agent", "late", []string{"message-1"}, run.d.now())
	next := c
	next.Record.ID = "approval-2"
	c = next
	if !wakes(early, "early") {
		t.Fatal("the wake did not pass to the next chat")
	}
	run.d.messageWakes.endTurn("native-agent", "late")
	// An approval whose asking chat is no longer open wakes nobody.
	gone := c
	gone.Record.ID = "approval-3"
	gone.Action = &askswire.ActionApproval{Context: "closed"}
	c = gone
	for _, chat := range []struct {
		call *listen.FramedCall
		name string
	}{{late, "late"}, {early, "early"}} {
		peer, err := chat.call.Peer()
		if err != nil {
			t.Fatal(err)
		}
		if wake, err := a.authorizeActionAnswerer(run.ctx, peer, chat.name, c, true); wake || err == nil {
			t.Fatal("an approval from a closed chat was answerable or woke a chat", chat.name, wake, err)
		}
	}
	if run.d.approvalOffers.offered("native-agent", "late", "approval-3") || run.d.approvalOffers.offered("native-agent", "early", "approval-3") {
		t.Fatal("an approval from a closed chat was offered")
	}

	// An approval offered to two chats and answered in one ends the waiting
	// record in the other; an expired one ends it in every chat it waits in.
	records := map[string]string{}
	a.rights.serviceEvent = func(_ context.Context, _, application, contextName, _ string, e msg.ServiceEvent) {
		records[application+"/"+contextName+"/"+e.Subject] = e.State
	}
	both := asks.ChoiceCandidate{Record: askswire.ChoiceRecord{ID: "approval-4"}, AskerProgram: c.AskerProgram, Action: &askswire.ActionApproval{Context: "ask"}}
	c = both
	if !wakes(late, "late") {
		t.Fatal("the later sender was not told of approval-4")
	}
	run.d.messageWakes.turn("native-agent", "late", []string{"message-2"}, run.d.now())
	if !wakes(early, "early") {
		t.Fatal("the wake did not pass to the next chat")
	}
	run.d.messageWakes.endTurn("native-agent", "late")
	earlyPeer, err := early.Peer()
	if err != nil {
		t.Fatal(err)
	}
	a.actionAnswered(run.ctx, earlyPeer, "early", both, asks.ActionApprovalOnce)
	if records["native-agent/late/approval-4"] != serviceEventStateAnswered || records["native-agent/early/approval-4"] != serviceEventStateAnswered {
		t.Fatalf("waiting records after the answer: %v", records)
	}
	expiring := both
	expiring.Record.ID = "approval-5"
	c = expiring
	if !wakes(late, "late") {
		t.Fatal("the later sender was not told of approval-5")
	}
	a.endApprovalOffers(run.ctx, "approval-5", serviceEventStateExpired, approvalChat{})
	if records["native-agent/late/approval-5"] != serviceEventStateExpired {
		t.Fatalf("waiting records after expiry: %v", records)
	}
	if serviceEventWakes(&msg.ServiceEvent{Service: serviceEventAsks, Subject: "approval-5", State: serviceEventStateExpired}) {
		t.Fatal("an expired approval record wakes the chat")
	}
}

// After a restart the chat that last sent the asking chat a message has a
// helper that runs and has not opened its inbox again. No other chat is
// told of the approval and no pair question is asked about another chat;
// once the helper opens its chat, that chat is told, once.
func TestApprovalWaitsForTheReconnectingChat(t *testing.T) {
	exe := testProgram(t)
	self, err := identity.SelfProcess()
	if err != nil {
		t.Fatal(err)
	}
	images := t.TempDir()
	answeringImage, askingImage := filepath.Join(images, "native-agent.exe"), filepath.Join(images, "asking-agent.exe")
	copyAgentImage(t, exe, answeringImage)
	copyAgentImage(t, exe, askingImage)
	run, _ := messages1608FixtureImage(t, answeringImage)
	enrollNativeAgent(t, run, "asking-agent", askingImage)
	a := run.f.a
	a.rights.applications = run.d
	if err := a.rights.policy.RegisterAction(grants.ApplicationMessageFullToolsAction); err != nil {
		t.Fatal(err)
	}
	run.d.roleDecode = func([]byte, string) (bool, error) { return false, nil }
	if err := run.d.attachApplicationV3(run.ctx, registration1459Decoder); err != nil {
		t.Fatal(err)
	}
	if _, err := a.rights.policy.PrepareMetaHolderContext(run.ctx); err != nil {
		t.Fatal(err)
	}
	store := &messageStore{dir: t.TempDir()}
	a.rights.messageThreads = store.threads
	charged := map[string]int{}
	a.rights.approvalWake = func(_ context.Context, application, _ string, wake approvalWakeRow) bool {
		charged[application+"/"+wake.ID]++
		return true
	}
	answerer := approvalAnswerer
	approvalAnswerer = func(_ context.Context, _ *applicationDirectory, application string) bool { return application == "native-agent" }
	t.Cleanup(func() { approvalAnswerer = answerer })
	openLiveChat(t, run, "asking-agent", "ask", askingImage)
	early := openLiveChat(t, run, "native-agent", "early", answeringImage)
	asking, ok := run.d.openChat(run.ctx, run.f.answerer.Account, "asking-agent", "ask")
	if !ok {
		t.Fatal("no live asking chat")
	}
	account := asking.subject.Account
	to := messageChat{Program: "app:asking-agent", Context: "ask"}
	if err := store.noteThread(run.ctx, account, messageChat{Program: "app:native-agent", Context: "early"}, to, 10); err != nil {
		t.Fatal(err)
	}
	if err := store.noteThread(run.ctx, account, messageChat{Program: "app:native-agent", Context: "back"}, to, 20); err != nil {
		t.Fatal(err)
	}
	// A helper of the answering app from before the restart still runs.
	run.d.mu.Lock()
	if run.d.reconnect.scanned == nil {
		run.d.reconnect.scanned = map[string]bool{}
	}
	run.d.reconnect.scanned["native-agent"] = true
	run.d.addReconnectCandidateLocked("native-agent", self, run.d.now(), "", "running")
	run.d.mu.Unlock()
	earlyRow, ok := run.d.openChat(run.ctx, account, "native-agent", "early")
	if !ok {
		t.Fatal("no live early chat")
	}
	if err := a.rights.policy.Set(earlyRow.subject, asks.AnswerAction, "app:asking-agent", true); err != nil {
		t.Fatal(err)
	}
	if row, _, ok := a.wakeCandidate(run.ctx, asking, "ask", true); ok {
		t.Fatal("the pair question would be about another chat while the last sender reconnects", row.context)
	}
	c := asks.ChoiceCandidate{Record: askswire.ChoiceRecord{ID: "approval-1"}, AskerProgram: identity.NormalizeSubjectProgram(askingImage),
		Action: &askswire.ActionApproval{Context: "ask"}}
	wakes := func(call *listen.FramedCall, contextName string) bool {
		t.Helper()
		peer, err := call.Peer()
		if err != nil {
			t.Fatal(err)
		}
		wake, err := a.authorizeActionAnswerer(run.ctx, peer, contextName, c, true)
		if err != nil {
			t.Fatal(contextName, err)
		}
		return wake
	}
	if wakes(early, "early") || len(charged) != 0 {
		t.Fatal("another chat was told while the last sender reconnects", charged)
	}
	back := openLiveChat(t, run, "native-agent", "back", answeringImage)
	if !wakes(back, "back") || wakes(early, "early") {
		t.Fatal("the reconnected chat was not the one told")
	}
	if charged["native-agent/approval-1"] != 1 || len(charged) != 1 {
		t.Fatal("one approval is charged once", charged)
	}
}
