//go:build windows

package main

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	askswire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	identity "github.com/openabstractions/abstraction-identity"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// An updated PC: Claude's helper registered as 0.9.0 left it, and the
// person's Allow that its chats answer OpenCode's approvals. After the
// update a new file at the same path registers again from its installed
// manifest, which declares states_turn_start. Its chat opens from that file,
// reports the person's turn and answers OpenCode's approval; the Allow still
// decides, and nobody is asked again.
func TestUpdatedClaudeHelperStillAnswersApprovals(t *testing.T) {
	old, ok := readDeclarations090(t)["claude"]
	if !ok {
		t.Fatal("no 0.9.0 declaration of claude")
	}
	// The update replaces the helper's file in its Program Files folder, as
	// preview .38's helper stands at the new helper's path. 0.9.0 answered no
	// approval, so no PC holds an Allow under another path.
	machine, _, _ := movedInstall(t)
	from := filepath.Join(machine, "provider.exe")
	to := from
	run := agent1478Fixture(t)
	decide := run.d.decide
	run.d.decide = func(ctx context.Context, s rwire.Subject, a, r string) (bool, error) {
		if a == ActionApplicationAnnounce {
			return true, nil
		}
		return decide(ctx, s, a, r)
	}
	t.Cleanup(run.d.closeNativeInboxes)
	run.d.roleDecode = func([]byte, string) (bool, error) { return false, nil }
	if err := run.d.attachApplicationV3(run.ctx, updateCarryDecoder); err != nil {
		t.Fatal(err)
	}
	enrollLegacy090(t, run, old, from)
	policy := run.f.a.rights.policy
	before := rwire.Subject{Account: run.f.answerer.Account, Program: identity.NormalizeSubjectProgram(from)}
	if err := policy.Set(before, asks.AnswerAction, "app:oa-opencode-integration", true); err != nil {
		t.Fatal(err)
	}
	exe := testProgram(t)
	copyAgentImage(t, exe, to)
	v, f := updateCarryFile(t, privateInput(t, "..", "adopters", "claude", "manifest"), to)
	if out := takeOver090(t, run, old.Name, from, v, f); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("0.9.1 registration: %+v", out)
	}
	waitDirectory(t, run.d, func() bool { return approvalAnswerer(run.ctx, run.d, old.Name) })
	if open := run.f.a.book.List(true); len(open) != 0 {
		t.Fatal("the update asked the person", open[0].Key)
	}

	// OpenCode asks; Claude's chat from the new path answers in the turn its
	// helper reported as the person's.
	askingImage := filepath.Join(t.TempDir(), "oa-opencode-integration.exe")
	copyAgentImage(t, exe, askingImage)
	enrollNativeAgent(t, run, "oa-opencode-integration", askingImage)
	a := run.f.a
	a.rights.applications = run.d
	if _, err := a.rights.policy.PrepareMetaHolderContext(run.ctx); err != nil {
		t.Fatal(err)
	}
	store, err := openMessageStore(t.TempDir(), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	a.rights.messageThreads = store.threads
	a.rights.approvalWake = func(context.Context, string, string, approvalWakeRow) bool { return true }
	openLiveChat(t, run, "oa-opencode-integration", "ask", askingImage)
	chat := openLiveChat(t, run, old.Name, "answer", to)
	answering, ok := run.d.openChat(run.ctx, run.f.answerer.Account, old.Name, "answer")
	if !ok || !identity.SameSubjectProgram(answering.subject.Program, to) {
		t.Fatal("no live chat of the updated helper")
	}
	if err := store.noteThread(run.ctx, answering.subject.Account, messageChat{Program: "app:" + old.Name, Context: "answer"}, messageChat{Program: "app:oa-opencode-integration", Context: "ask"}, 10); err != nil {
		t.Fatal(err)
	}
	owner := &messagesReceiver{host: &applicationsHost{directory: run.d, messages: store}, call: chat, ctx: run.ctx}
	if out, err := owner.PersonTurn(answering.instance, "answer"); err != nil || out.Outcome != msg.OutcomePage {
		t.Fatal("person turn", out, err)
	}
	peer, err := chat.Peer()
	if err != nil {
		t.Fatal(err)
	}
	c := asks.ChoiceCandidate{Record: askswire.ChoiceRecord{ID: "approval-1"}, AskerProgram: identity.NormalizeSubjectProgram(askingImage),
		Action: &askswire.ActionApproval{Context: "ask"}}
	if _, err := a.authorizeActionAnswerer(run.ctx, peer, "answer", c, false); err != nil {
		t.Fatal("the updated helper's person turn cannot answer:", err)
	}
}
