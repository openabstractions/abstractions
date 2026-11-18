//go:build windows

package main

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	askswire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	watch "github.com/openabstractions/abstraction-watch/go"
)

// After a restart the chat that last sent the asking chat a message has a
// helper that runs and has not opened its inbox again. The pair question
// about it waits; once that chat is open again and lists approvals, the
// person is asked once.
func TestPairQuestionIsAskedOnceTheReconnectingChatIsBack(t *testing.T) {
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
	a.rights.approvalWake = func(context.Context, string, string, approvalWakeRow) bool { return true }
	answerer := approvalAnswerer
	approvalAnswerer = func(_ context.Context, _ *applicationDirectory, application string) bool { return application == "native-agent" }
	t.Cleanup(func() { approvalAnswerer = answerer })
	askingCall := openLiveChat(t, run, "asking-agent", "ask", askingImage)
	asking, ok := run.d.openChat(run.ctx, run.f.answerer.Account, "asking-agent", "ask")
	if !ok {
		t.Fatal("no live asking chat")
	}
	account := asking.subject.Account
	if err := store.noteThread(run.ctx, account, messageChat{Program: "app:native-agent", Context: "back"}, messageChat{Program: "app:asking-agent", Context: "ask"}, 20); err != nil {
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

	askingPeer, err := askingCall.Peer()
	if err != nil {
		t.Fatal(err)
	}
	// An entry left by an asking chat that has closed.
	closed := skippedPair{account, "asking-agent", "closed"}
	skippedActionPairs.Store("closed", closed)
	t.Cleanup(func() { skippedActionPairs.Delete("closed") })
	action := askswire.ActionApproval{Context: "ask", Kind: askswire.ActionApprovalKindRepeatedCall}
	if agent, err := a.authorizeActionAsk(run.ctx, askingPeer, action); err != nil || !agent {
		t.Fatal("the approval was not left to an agent", agent, err)
	}
	if _, kept := skippedActionPairs.Load("closed"); kept {
		t.Fatal("a closed asking chat's skipped pair was kept")
	}
	if open := a.book.List(true); len(open) != 0 {
		t.Fatal("a pair question was asked while the chat reconnects", open[0].Key)
	}

	back := openLiveChat(t, run, "native-agent", "back", answeringImage)
	backPeer, err := back.Peer()
	if err != nil {
		t.Fatal(err)
	}
	c := asks.ChoiceCandidate{Record: askswire.ChoiceRecord{ID: "approval-1"}, AskerProgram: identity.NormalizeSubjectProgram(askingImage), Action: &action}
	//unchecked: the chat is not allowed yet; the listing refuses it
	a.authorizeActionAnswerer(run.ctx, backPeer, "back", c, true)
	deadline, _ := t.Deadline()
	outcome, err := a.book.ChangeGate().Wait(run.ctx, min(watch.MaxWait, time.Until(deadline)), watch.Probe{
		Read:    func() (bool, error) { return len(a.book.List(true)) > 0, nil },
		Recheck: func() error { return nil },
	})
	if err != nil || outcome != watch.Answered {
		t.Fatal("no pair question once the chat was back", outcome, err)
	}
	//unchecked: the second listing is refused as the first
	a.authorizeActionAnswerer(run.ctx, backPeer, "back", c, true)
	if open := a.book.List(true); len(open) != 1 {
		t.Fatalf("%d open questions; want the one pair question", len(open))
	}
}
