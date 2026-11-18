package main

import (
	"fmt"
	"slices"
	"testing"
	"time"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstraction-facade/go/grants"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// TestEachTurnReadsOneRunAtOneToolLevel: the real runtime, store, Rights and
// asks, on the open-chat path through the wire. The receiving chat gets, in
// order, A1 from a sender chat with the person's full-tools rule, B1 from a
// sender chat without it, and A2. The runtime restarts between the turns.
//
//   - A chat whose integration limits its tools: turn 1 reads A1 and A2 at
//     full level, turn 2 is offered at once and reads B1 reply-only.
//   - A chat whose integration keeps its tools: turn 1 reads A1 and A2. B1
//     starts no turn and stays unread; B's question is raised once and holds
//     no turn; B's sends read work_not_allowed. The person's Allow for B
//     starts turn 2, which reads B1 at full level.
//
// Every message is read exactly once. A paired computer's message is
// reply-only (TestPairedComputerIsAlwaysReplyOnly).
//
// The runtime also restarts between turn 1's TurnWake and its first read:
// the chat's wake record keeps the started turn's level. In the third case
// more than 4,096 other chats are offered a wake there instead; the started
// turn's level stays.
func TestEachTurnReadsOneRunAtOneToolLevel(t *testing.T) {
	for _, c := range []struct{ name, kind string }{{"limits", "limits"}, {"keeps", "keeps"}, {"many-chats", "limits"}} {
		kind := c.kind
		t.Run(c.name, func(t *testing.T) {
			r := fullToolsRuntime(t)
			host, store := r.f.other.host, r.f.other.host.messages
			store.turnLevels.declared = func(application string) (bool, bool) {
				return kind == "limits", application == "other-agent"
			}
			receiverSubject := rwire.Subject{Account: r.f.otherSubject.Account, Program: r.f.otherProgram}
			if err := r.f.run.f.a.rights.policy.Set(receiverSubject, grants.ApplicationMessageFullToolsAction, grants.MessageFullToolsChatResource("native-agent", "source"), true); err != nil {
				t.Fatal(err)
			}
			r.note(t, "a1")
			// B writes from another chat of its app, which holds no rule.
			senderB := messageActor{Account: r.f.self.Account, Program: r.f.selfProgram, Application: "native-agent", Context: "source-b"}
			b1Request := messagesStateRequest(r.f, "b1", msg.KindNote)
			if out := store.accept(r.f.run.ctx, senderB, r.f.otherProgram, b1Request, false, ""); out.Outcome != msg.OutcomeSent {
				t.Fatal("B1", out)
			}
			b1 := store.key(senderB, b1Request.IdempotencyKey)
			r.note(t, "a2")
			var read []string
			// restart drops what the runtime holds in memory; the inbox and
			// the chat's record stay.
			restart := func() {
				store.turnLevels.chats, store.turnLevels.keys = nil, nil
				store.wakeOffers = messageWakeOffers{}
			}
			// between runs after turn 1's TurnWake, before its first read.
			between := restart
			if c.name == "many-chats" {
				between = func() {
					for i := range messageTurnLevelKeys + 4 {
						store.turnLevels.offer(fmt.Sprintf("other-chat-%d", i), "", false, store.now())
					}
				}
			}
			headers := func() msg.Page {
				t.Helper()
				page, err := r.receiver.Wait("", "target", msg.ViewHeaders, "", "", 0)
				if err != nil || page.Outcome != msg.OutcomePage {
					t.Fatal("headers", page, err)
				}
				return page
			}
			turn := func(wake string, between func()) []string {
				t.Helper()
				if out, err := r.receiver.TurnWake(r.ri, "target", wake); err != nil || out.Outcome != msg.OutcomePage {
					t.Fatal("TurnWake", wake, out, err)
				}
				if between != nil {
					between()
				}
				page, err := r.receiver.Wait(r.ri, "target", msg.ViewBody, "", "", 0)
				if err != nil || page.Outcome != msg.OutcomePage {
					t.Fatal("read", page, err)
				}
				bodies := runPageBodies(page)
				read = append(read, bodies...)
				if out, err := r.receiver.TurnWake(r.ri, "target", ""); err != nil || out.Outcome != msg.OutcomePage {
					t.Fatal("turn end", out, err)
				}
				return bodies
			}
			first := headers()
			if first.Wake == "" {
				t.Fatal("A1 offered no wake")
			}
			if got := turn(first.Wake, between); !slices.Equal(got, []string{"dummy a1", "dummy a2"}) {
				t.Fatal("turn 1 read", got)
			}
			// The runtime restarts between the turns.
			restart()
			receiving := messageActor{Account: r.f.otherSubject.Account, Program: r.f.otherProgram, Application: "other-agent", Context: "target"}
			if kind == "keeps" {
				// B's question was raised when B1 would have started a turn,
				// and it holds no turn.
				questions := func() []string {
					var ids []string
					host.wakeFullToolsWatches.Range(func(id, _ any) bool { ids = append(ids, id.(string)); return true })
					return ids
				}
				asked := questions()
				if len(asked) != 1 {
					t.Fatal("B's questions", asked)
				}
				if second := headers(); second.Wake != "" {
					t.Fatal("B1 offered a wake in a chat that keeps its tools", second.Wake)
				}
				if again := questions(); !slices.Equal(again, asked) {
					t.Fatal("B was asked again", again, asked)
				}
				// Activity reads why B1 waits.
				if record, err := store.readRecord(r.f.run.ctx, b1); err != nil || record == nil || record.Start == nil || record.Start.State != messageStartWorkNotAllowed {
					t.Fatal("B1's start state on the open path", record, err)
				}
				pending := msg.FullToolsResult{Question: asked[0]}
				if blocked := host.workNotAllowed(r.f.run.ctx, senderB, receiving); blocked == nil || *blocked != msg.WakeBlockedWorkNotAllowed {
					t.Fatal("B's send does not read work_not_allowed", blocked)
				}
				if blocked := host.workNotAllowed(r.f.run.ctx, messageActor{Account: r.f.self.Account, Program: r.f.selfProgram, Application: "native-agent", Context: "source"}, receiving); blocked != nil {
					t.Fatal("A's send reads", *blocked)
				}
				// The person allows B.
				answer(t, r.f.run.f, pending.Question, "allow")
				snapshot, err := r.f.run.f.a.rights.policy.OperatorSnapshot()
				if err != nil {
					t.Fatal(err)
				}
				if edit, err := r.f.run.f.a.applyOperatorAllow(r.f.run.ctx, r.f.run.f.panel, snapshot.Revision, pending.Question, func() error { return nil }); err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
					t.Fatal("the person's Allow", edit, err)
				}
			}
			// Turn 2 is offered with no second trigger.
			var second msg.Page
			for second = headers(); second.Wake == ""; second = headers() {
				if deadline, ok := t.Deadline(); ok && time.Now().After(deadline.Add(-10*time.Second)) {
					t.Fatal("B1 got no turn")
				}
				time.Sleep(20 * time.Millisecond)
			}
			if got := turn(second.Wake, restart); !slices.Equal(got, []string{"dummy b1"}) {
				t.Fatal("turn 2 read", got)
			}
			if full := host.wokenTurnLevel(r.f.run.ctx, receiving, second.Wake); full != (kind == "keeps") {
				t.Fatal("turn 2's level full", full)
			}
			// The person's own turn finds nothing left.
			if page, err := r.receiver.Wait(r.ri, "target", msg.ViewBody, "", "", 0); err != nil || len(page.Messages) != 0 {
				t.Fatal("left over", runPageBodies(page), err)
			}
			if !slices.Equal(read, []string{"dummy a1", "dummy a2", "dummy b1"}) {
				t.Fatal("read", read)
			}
		})
	}
}

// A paired computer's message reads at reply-only level whatever rule names
// its claimed app: in a chat that keeps its tools it starts no turn and asks
// the person nothing, and its sender reads work_not_allowed.
func TestPairedComputerIsAlwaysReplyOnly(t *testing.T) {
	r := fullToolsRuntime(t)
	host := r.f.other.host
	host.messages.turnLevels.declared = func(application string) (bool, bool) { return false, application == "other-agent" }
	receiverSubject := rwire.Subject{Account: r.f.otherSubject.Account, Program: r.f.otherProgram}
	for _, resource := range []string{"app:native-agent", grants.MessageFullToolsChatResource("native-agent", "source")} {
		if err := r.f.run.f.a.rights.policy.Set(receiverSubject, grants.ApplicationMessageFullToolsAction, resource, true); err != nil {
			t.Fatal(err)
		}
	}
	paired := messageActor{Account: r.f.self.Account, Program: "remote:" + "a", Application: "native-agent", Context: "source", Remote: &messageRemoteActor{PeerLabel: "Other PC"}}
	if host.messageToolLevel(r.f.run.ctx, &messageRecord{Actor: paired}, r.f.otherSubject.Account, "other-agent", r.f.otherProgram, host.directory.readReceiverWake(r.f.run.ctx, "other-agent")) {
		t.Fatal("a paired computer's message read at full level")
	}
	local := paired
	local.Remote, local.Program = nil, r.f.selfProgram
	if !host.messageToolLevel(r.f.run.ctx, &messageRecord{Actor: local}, r.f.otherSubject.Account, "other-agent", r.f.otherProgram, host.directory.readReceiverWake(r.f.run.ctx, "other-agent")) {
		t.Fatal("the local sender with the rule read reply-only")
	}
	receiving := messageActor{Account: r.f.otherSubject.Account, Program: r.f.otherProgram, Application: "other-agent", Context: "target"}
	if blocked := host.workNotAllowed(r.f.run.ctx, paired, receiving); blocked == nil || *blocked != msg.WakeBlockedWorkNotAllowed {
		t.Fatal("the paired sender does not read work_not_allowed", blocked)
	}
	// No question is raised for it: the chat's question watch stays empty.
	host.askUnheldWakes(r.f.run.ctx, receiving, []messageUnheldWake{{key: "k", record: &messageRecord{Actor: paired}}})
	watched := 0
	host.wakeFullToolsWatches.Range(func(any, any) bool { watched++; return true })
	if watched != 0 {
		t.Fatal("a paired computer's message raised a question")
	}
}

// An offered wake whose turn never starts holds its level for
// messageTurnOfferLease only: three minutes on, well inside a started turn's
// lease, it holds none. In a chat that keeps its tools, whose program
// states no person's turn, the person's own read after it reads every
// level: A1 and B1.
func TestAnOfferThatStartsNoTurnHoldsItsLevelBriefly(t *testing.T) {
	r := fullToolsRuntime(t)
	store := r.f.other.host.messages
	store.turnLevels.declared = func(application string) (bool, bool) { return false, application == "other-agent" }
	receiverSubject := rwire.Subject{Account: r.f.otherSubject.Account, Program: r.f.otherProgram}
	if err := r.f.run.f.a.rights.policy.Set(receiverSubject, grants.ApplicationMessageFullToolsAction, grants.MessageFullToolsChatResource("native-agent", "source"), true); err != nil {
		t.Fatal(err)
	}
	r.note(t, "a1")
	senderB := messageActor{Account: r.f.self.Account, Program: r.f.selfProgram, Application: "native-agent", Context: "source-b"}
	if out := store.accept(r.f.run.ctx, senderB, r.f.otherProgram, messagesStateRequest(r.f, "b1", msg.KindNote), false, ""); out.Outcome != msg.OutcomeSent {
		t.Fatal("B1", out)
	}
	base, shift := time.Now(), time.Duration(0)
	store.now = func() time.Time { return base.Add(shift) }
	if page, err := r.receiver.Wait("", "target", msg.ViewHeaders, "", "", 0); err != nil || page.Wake == "" {
		t.Fatal("A1 offered no wake", page, err)
	}
	shift = 3 * time.Minute
	page, err := r.receiver.Wait(r.ri, "target", msg.ViewBody, "", "", 0)
	if err != nil || page.Outcome != msg.OutcomePage {
		t.Fatal("read", page, err)
	}
	if got := runPageBodies(page); !slices.Equal(got, []string{"dummy a1", "dummy b1"}) {
		t.Fatal("the person's read", got)
	}
}

// A paired computer's sender reads work_not_allowed in the answer the
// receiving runtime returns through the peer, for a chat whose integration
// keeps its tools, and nothing for one whose integration limits them.
func TestPairedSenderReadsWorkNotAllowedThroughThePeer(t *testing.T) {
	f := pairedMessagesFixture(t)
	instance, ctx := f.sender(t, 0)
	f.permit(t, 0, "app:other-agent")
	limits := false
	f.nodes[1].reader.host.messages.turnLevels.declared = func(application string) (bool, bool) {
		return limits, application == "other-agent"
	}
	out, err := f.nodes[0].reader.Send(instance, ctx, f.request(0, "keeps"))
	if err != nil || out.Outcome != msg.OutcomeSent || out.WakeBlocked == nil || *out.WakeBlocked != msg.WakeBlockedWorkNotAllowed || out.ReceiverWatching {
		t.Fatal("a chat that keeps its tools", out, err)
	}
	limits = true
	out, err = f.nodes[0].reader.Send(instance, ctx, f.request(0, "limits"))
	if err != nil || out.Outcome != msg.OutcomeSent || out.WakeBlocked != nil {
		t.Fatal("a chat that limits its tools", out, err)
	}
}
