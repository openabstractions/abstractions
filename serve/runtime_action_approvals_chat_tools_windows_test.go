//go:build windows

package main

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	askswire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
)

// The person's yes that one asking chat may direct the answering app with
// full tools stops that app answering the chat's approvals, the same as a
// yes for the whole asking app.
// actionPairFixture is one allowed pair: the answering chat "late" of
// native-agent shares a thread with the asking chat "ask" of asking-agent.
type actionPairFixture struct {
	run       *selfRegisteredRun
	a         *runtimeAsks
	peer      *identity.Peer
	answering nativeInbox
	c         asks.ChoiceCandidate
	wakes     int
	// owner is the answering chat's helper, the retained native owner of
	// its inbox, as it reports turn starts.
	owner *messagesReceiver
}

// personTurn reports, as the answering chat's helper does, that the person
// started the chat's current turn.
func (f *actionPairFixture) personTurn(t *testing.T) {
	t.Helper()
	if out, err := f.owner.PersonTurn(f.answering.instance, "late"); err != nil || out.Outcome != msg.OutcomePage {
		t.Fatal("person turn", out, err)
	}
}

func newActionPairFixture(t *testing.T) *actionPairFixture {
	t.Helper()
	exe := testProgram(t)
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
	store, err := openMessageStore(t.TempDir(), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	a.rights.messageThreads = store.threads
	f := &actionPairFixture{}
	a.rights.approvalWake = func(context.Context, string, string, approvalWakeRow) bool { f.wakes++; return true }
	openLiveChat(t, run, "asking-agent", "ask", askingImage)
	late := openLiveChat(t, run, "native-agent", "late", answeringImage)
	answering, ok := run.d.openChat(run.ctx, run.f.answerer.Account, "native-agent", "late")
	if !ok {
		t.Fatal("no live answering chat")
	}
	if err := store.noteThread(run.ctx, answering.subject.Account, messageChat{Program: "app:native-agent", Context: "late"}, messageChat{Program: "app:asking-agent", Context: "ask"}, 10); err != nil {
		t.Fatal(err)
	}
	answerer := approvalAnswerer
	approvalAnswerer = func(_ context.Context, _ *applicationDirectory, application string) bool { return application == "native-agent" }
	t.Cleanup(func() { approvalAnswerer = answerer })
	if err := a.rights.policy.Set(answering.subject, asks.AnswerAction, "app:asking-agent", true); err != nil {
		t.Fatal(err)
	}
	c := asks.ChoiceCandidate{Record: askswire.ChoiceRecord{ID: "approval-1"}, AskerProgram: identity.NormalizeSubjectProgram(askingImage),
		Action: &askswire.ActionApproval{Context: "ask"}}
	peer, err := late.Peer()
	if err != nil {
		t.Fatal(err)
	}
	f.run, f.a, f.peer, f.answering, f.c = run, a, peer, answering, c
	f.owner = &messagesReceiver{host: &applicationsHost{directory: run.d, messages: store}, call: late, ctx: run.ctx}
	return f
}

func TestReviewPerChatFullToolsRefusesAnswering(t *testing.T) {
	f := newActionPairFixture(t)
	a, run, answering, peer, c := f.a, f.run, f.answering, f.peer, f.c
	if _, err := a.authorizeActionAnswerer(run.ctx, peer, "late", c, true); err != nil {
		t.Fatal("the allowed pair cannot answer", err)
	}
	receiving := answering.subject
	if answering.admission != nil {
		receiving.Program = answering.admission.Image.Program
	}
	if err := a.rights.policy.Set(receiving, grants.ApplicationMessageFullToolsAction, grants.MessageFullToolsChatResource("asking-agent", "ask"), true); err != nil {
		t.Fatal(err)
	}
	if _, err := a.authorizeActionAnswerer(run.ctx, peer, "late", c, true); err == nil {
		t.Fatal("a chat that may direct the answering app with full tools had its approval answered")
	}
}

// An answer only decides: inside the Book edit it reserves no wake and
// records no offer, even for a chat that was never told of the approval.
func TestAnActionAnswerReservesNoWake(t *testing.T) {
	f := newActionPairFixture(t)
	f.personTurn(t)
	if _, err := f.a.authorizeActionAnswerer(f.run.ctx, f.peer, "late", f.c, false); err != nil {
		t.Fatal("the allowed pair cannot answer", err)
	}
	if f.wakes != 0 || f.run.d.approvalOffers.offered("native-agent", "late", f.c.Record.ID) {
		t.Fatal("the answer reserved a wake", f.wakes)
	}
	if wake, err := f.a.authorizeActionAnswerer(f.run.ctx, f.peer, "late", f.c, true); err != nil || !wake || f.wakes != 1 {
		t.Fatal("listing did not tell the chat", wake, err, f.wakes)
	}
}

// An answer records the answering helper's held name, the subject its inbox
// row carries; a chat that is not the caller's names nobody.
func TestAnActionAnswerNamesTheHelpersHeldName(t *testing.T) {
	f := newActionPairFixture(t)
	if name, ok := f.a.actionAnswererName(f.run.ctx, f.peer, "late"); !ok || name != f.answering.subject.Program {
		t.Fatal("held name", name, ok, f.answering.subject.Program)
	}
	if name, ok := f.a.actionAnswererName(f.run.ctx, f.peer, "ask"); ok {
		t.Fatal("another program's chat named an answerer", name)
	}
}

// An answer comes only from a turn whose start the runtime holds: none
// before the helper reports one, the person's after PersonTurn, and none
// again once the chat's next turn starts without a person's report.
func TestUnreportedTurnAnswersNoActionApproval(t *testing.T) {
	f := newActionPairFixture(t)
	answer := func() error {
		_, err := f.a.authorizeActionAnswerer(f.run.ctx, f.peer, "late", f.c, false)
		return err
	}
	if err := answer(); err == nil {
		t.Fatal("a turn nobody reported answered")
	}
	if wake, err := f.a.authorizeActionAnswerer(f.run.ctx, f.peer, "late", f.c, true); err != nil || !wake {
		t.Fatal("listing refused while no start was reported", wake, err)
	}
	f.personTurn(t)
	if err := answer(); err != nil {
		t.Fatal("the person's turn cannot answer", err)
	}
	if out, err := f.owner.TurnWake(f.answering.instance, "late", ""); err != nil || out.Outcome != msg.OutcomePage {
		t.Fatal("turn wake", out, err)
	}
	if err := answer(); err == nil {
		t.Fatal("a turn after the person's turn answered without a report")
	}
}
