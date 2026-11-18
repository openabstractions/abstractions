package main

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// TestClosedChatOffersTheNextTurnAtItsLevel: the closed path, through the
// real registry, start, Rights and asks, with the example integration whose
// helper answers wake_end. The closed chat receives A1 from a sender chat
// with the person's full-tools rule, B1 from a sender chat without it, and
// A2. The integration's woken turn 1 reads A1 and A2 at full level.
//
//   - Claude's kind, whose integration limits its tools: the turn's end
//     offers B1's start, and its wake asks for a reply-only turn.
//   - Codex's kind, whose integration keeps its tools: B1 starts no turn,
//     reads the start state work_not_allowed that Activity shows, and B's
//     question is raised once. The person's Allow decides B1 again, and its
//     wake asks for a full-level turn.
func TestClosedChatOffersTheNextTurnAtItsLevel(t *testing.T) {
	for _, kind := range []string{"limits", "keeps"} {
		t.Run(kind, func(t *testing.T) {
			app, panel := exampleIntegrationDocuments(t)
			if kind == "keeps" {
				app, panel = exampleHostUnlimitedDocuments(t)
			}
			f := newExampleWakeFlowOf(t, "", offeringWakeEnd(app), panel)
			f.run.d.panelProof = func(context.Context, string) error { return nil }
			helper := &heldTurnEndHelper{exampleIntegrationHelper: f.helper, entered: make(chan struct{}), release: make(chan struct{})}
			f.h.integrations = helper
			f.h.messageNotices = f.run.f.a
			f.h.messageAudit = f.store.audit
			policy := f.policy.policy
			receiver := rwire.Subject{Account: f.run.d.owner, Program: identity.NormalizeSubjectProgram(f.program)}
			if err := policy.Set(receiver, grants.ApplicationMessageFullToolsAction, grants.MessageFullToolsChatResource(f.actor.Application, f.actor.Context), true); err != nil {
				t.Fatal(err)
			}
			resource := ""
			f.h.messageRights.firstUse = func(_ context.Context, _ rwire.Subject, _ func() asks.Publisher, _, target string) string {
				resource = target
				return "pending"
			}
			a1, a1Record, _ := f.send(0)
			if err := f.h.progressMessageStartSettled(f.run.ctx, a1, a1Record); err != nil {
				t.Fatal(err)
			}
			if resource == "" {
				t.Fatal("no start permit asked")
			}
			if err := policy.Set(rwire.Subject{Account: f.actor.Account, Program: f.actor.Program}, grants.ApplicationMessageStartAction, resource, true); err != nil {
				t.Fatal(err)
			}
			senderB := f.actor
			senderB.Context = "source-b"
			request := msg.SendRequest{To: "app:" + exampleIntegrationApp, Context: f.chat, Kind: msg.KindQuestion, Subject: "b1", Body: "b1", IdempotencyKey: "b1",
				ExpiresUnixMs: time.Now().Add(exampleMessageLifetime).UnixMilli(), AnswerByUnixMs: time.Now().Add(exampleAnswerBy).UnixMilli()}
			if out := f.store.accept(f.run.ctx, senderB, receiver.Program, request, false, ""); out.Outcome != msg.OutcomeSent {
				t.Fatal("B1", out)
			}
			b1 := f.store.key(senderB, "b1")
			a2, _, _ := f.send(1)

			released := false
			defer func() {
				if !released {
					close(helper.release)
				}
			}()
			first, err := f.store.readRecord(f.run.ctx, a1)
			if err != nil || first == nil {
				t.Fatal(first, err)
			}
			if err := f.h.progressMessageStart(f.run.ctx, a1, first); err != nil && !errors.Is(err, errMessageStartLater) {
				t.Fatal(err)
			}
			select {
			case <-helper.entered:
			case <-t.Context().Done():
				t.Fatal("turn 1's wake_end was never asked")
			}
			calls := f.helper.calls()
			if len(calls) != 1 || calls[0].LimitHostTools {
				t.Fatalf("turn 1's wake: %+v", calls)
			}
			// The woken turn reads A1 and A2 at its full level.
			permitted := map[string]string{}
			for _, key := range []string{a1, a2} {
				r, err := f.store.readRecord(f.run.ctx, key)
				if err != nil || r == nil {
					t.Fatal(key, r, err)
				}
				permitted[key] = r.Token
			}
			page, _ := f.store.deliveryPage(f.run.ctx, f.run.d.owner, receiver.Program, f.chat, "turn-1", "", true, permitted, nil)
			if len(page.Messages) != 2 {
				t.Fatalf("turn 1 read %d messages", len(page.Messages))
			}
			f.store.deliveryPage(f.run.ctx, f.run.d.owner, receiver.Program, f.chat, "turn-1", page.Cursor, true, permitted, nil)
			close(helper.release)
			released = true
			f.h.messageStarts.wait()

			if kind == "keeps" {
				r := f.wakeOnce(t, b1)
				if r.Start.State != messageStartWorkNotAllowed || len(f.helper.calls()) != 1 {
					t.Fatalf("B1 in a chat that keeps its tools: start %+v, wakes %d", r.Start, len(f.helper.calls()))
				}
				var asked []string
				f.h.wakeFullToolsWatches.Range(func(id, _ any) bool { asked = append(asked, id.(string)); return true })
				if len(asked) != 1 {
					t.Fatal("B's questions", asked)
				}
				f.wakeOnce(t, b1)
				again := 0
				f.h.wakeFullToolsWatches.Range(func(any, any) bool { again++; return true })
				if again != 1 || len(f.helper.calls()) != 1 {
					t.Fatalf("B1 decided again: questions %d, wakes %d", again, len(f.helper.calls()))
				}
				answer(t, f.run.f, asked[0], "allow")
				snapshot, err := f.run.f.a.rights.policy.OperatorSnapshot()
				if err != nil {
					t.Fatal(err)
				}
				if edit, err := f.run.f.a.applyOperatorAllow(f.run.ctx, f.run.f.panel, snapshot.Revision, asked[0], func() error { return nil }); err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
					t.Fatal("the person's Allow", edit, err)
				}
			}
			f.wakeOnce(t, b1)
			f.h.messageStarts.wait()
			calls = f.helper.calls()
			if len(calls) != 2 || calls[1].LimitHostTools != (kind == "limits") {
				t.Fatalf("turn 2's wake: %+v", calls)
			}
		})
	}
}

// A closed chat's wake whose helper started no turn leaves no woken turn's
// level: the chat's next read, the person's own, reads every level.
func TestClosedWakeThatStartsNoTurnHoldsNoLevel(t *testing.T) {
	f, key, _ := newNoTurnWakeFlow(t, "unavailable:not_started")
	f.wakeOnce(t, key)
	f.h.messageStarts.wait()
	if len(f.helper.calls()) != 1 {
		t.Fatalf("wakes: %d", len(f.helper.calls()))
	}
	receiving := messageActor{Account: f.run.d.owner, Program: identity.NormalizeSubjectProgram(f.program), Application: exampleIntegrationApp, Context: f.chat}
	if level := f.store.wokenLevel(f.run.ctx, receiving); level != nil {
		t.Fatalf("a wake that started no turn holds level full=%v", *level)
	}
}

// heldLevelFlow is a closed chat of the example integration, which limits
// its tools and offers no wake_end, with sender A's chat holding the
// full-tools rule and A1 woken once: turn 1 runs at full level and has read
// A1. shift moves the message store's clock on.
type heldLevelFlow struct {
	*exampleWakeFlow
	receiving messageActor
	program   string
	shift     *atomic.Int64
}

func newHeldLevelFlow(t *testing.T) *heldLevelFlow {
	app, panel := exampleIntegrationDocuments(t)
	f := newExampleWakeFlowOf(t, "", app, panel)
	shift := new(atomic.Int64)
	f.store.now = func() time.Time { return time.Now().Add(time.Duration(shift.Load())) }
	f.run.d.panelProof = func(context.Context, string) error { return nil }
	f.h.messageNotices = f.run.f.a
	f.h.messageAudit = f.store.audit
	policy := f.policy.policy
	receiver := rwire.Subject{Account: f.run.d.owner, Program: identity.NormalizeSubjectProgram(f.program)}
	if err := policy.Set(receiver, grants.ApplicationMessageFullToolsAction, grants.MessageFullToolsChatResource(f.actor.Application, f.actor.Context), true); err != nil {
		t.Fatal(err)
	}
	resource := ""
	f.h.messageRights.firstUse = func(_ context.Context, _ rwire.Subject, _ func() asks.Publisher, _, target string) string {
		resource = target
		return "pending"
	}
	a1, a1Record, _ := f.send(0)
	if err := f.h.progressMessageStartSettled(f.run.ctx, a1, a1Record); err != nil {
		t.Fatal(err)
	}
	if resource == "" {
		t.Fatal("no start permit asked")
	}
	if err := policy.Set(rwire.Subject{Account: f.actor.Account, Program: f.actor.Program}, grants.ApplicationMessageStartAction, resource, true); err != nil {
		t.Fatal(err)
	}
	h := &heldLevelFlow{exampleWakeFlow: f, program: receiver.Program, shift: shift,
		receiving: messageActor{Account: f.run.d.owner, Program: receiver.Program, Application: exampleIntegrationApp, Context: f.chat}}
	f.wakeOnce(t, a1)
	if calls := f.helper.calls(); len(calls) != 1 || calls[0].LimitHostTools {
		t.Fatalf("turn 1's wake: %+v", calls)
	}
	h.full(t, "turn 1")
	h.read(t, a1)
	return h
}

// read is the woken turn reading key, which leaves it acknowledged.
func (h *heldLevelFlow) read(t *testing.T, key string) {
	t.Helper()
	r, err := h.store.readRecord(h.run.ctx, key)
	if err != nil || r == nil {
		t.Fatal(key, r, err)
	}
	permitted := map[string]string{key: r.Token}
	page, _ := h.store.deliveryPage(h.run.ctx, h.run.d.owner, h.program, h.chat, "turn-1", "", true, permitted, nil)
	if len(page.Messages) != 1 {
		t.Fatalf("the turn read %d messages", len(page.Messages))
	}
	h.store.deliveryPage(h.run.ctx, h.run.d.owner, h.program, h.chat, "turn-1", page.Cursor, true, permitted, nil)
}

// full fails unless the chat's reads are a woken turn's at full level.
func (h *heldLevelFlow) full(t *testing.T, when string) {
	t.Helper()
	if level := h.store.wokenLevel(h.run.ctx, h.receiving); level == nil || !*level {
		t.Fatalf("%s: the running turn's level is %v", when, level)
	}
}

// answer sets the helper's answer to every later wake.
func (h *heldLevelFlow) answer(answer string) {
	h.helper.mu.Lock()
	h.helper.answer = answer
	h.helper.mu.Unlock()
}

// sendB sends a question from B's chat, which holds no full-tools rule.
func (h *heldLevelFlow) sendB(t *testing.T, id string) string {
	t.Helper()
	sender := h.actor
	sender.Context = "source-b"
	request := msg.SendRequest{To: "app:" + exampleIntegrationApp, Context: h.chat, Kind: msg.KindQuestion, Subject: id, Body: id, IdempotencyKey: id,
		ExpiresUnixMs: time.Now().Add(exampleMessageLifetime).UnixMilli(), AnswerByUnixMs: time.Now().Add(exampleAnswerBy).UnixMilli()}
	if out := h.store.accept(h.run.ctx, sender, h.program, request, false, ""); out.Outcome != msg.OutcomeSent {
		t.Fatal(id, out)
	}
	return h.store.key(sender, id)
}

// A started woken turn of an integration without wake_end keeps its level
// while other messages of the chat wait. A wake at its own level whose
// helper answers busy leaves the level as it is. A wake for a message that
// arrives behind one of the other level waits for that turn without asking
// the helper, whatever its own level, and the oldest waiting message
// decides the next turn's level: the turn's end hands them back, and the
// next turn reads B1's level.
func TestAWokenTurnKeepsItsLevelWhileAnotherWaits(t *testing.T) {
	h := newHeldLevelFlow(t)
	h.answer("unavailable:busy")
	a2, _, _ := h.send(1)
	h.wakeOnce(t, a2)
	if len(h.helper.calls()) != 2 {
		t.Fatalf("A2's wake at the turn's own level was not offered: %d wakes", len(h.helper.calls()))
	}
	h.full(t, "after a busy wake at the same level")
	h.read(t, a2)

	b1 := h.sendB(t, "b1")
	r := h.wakeOnce(t, b1)
	if len(h.helper.calls()) != 2 || r.Start.State != "unknown" || r.Start.Again <= h.store.now().UnixMilli() {
		t.Fatalf("B1 behind a turn of the other level: start %+v, wakes %d", r.Start, len(h.helper.calls()))
	}
	h.full(t, "after a wake at the other level")
	a3, _, _ := h.send(2)
	if r := h.wakeOnce(t, a3); len(h.helper.calls()) != 2 || r.Start.State != "unknown" {
		t.Fatalf("A3 behind B1: start %+v, wakes %d", r.Start, len(h.helper.calls()))
	}

	h.answer("")
	if err := h.h.endChatTurn(h.run.ctx, h.receiving); err != nil {
		t.Fatal(err)
	}
	h.wakeOnce(t, a3)
	h.h.messageStarts.wait()
	if calls := h.helper.calls(); len(calls) != 3 || !calls[2].LimitHostTools {
		t.Fatalf("the turn after turn 1 ended: %+v", calls)
	}
}

// A second wake at the running turn's level whose helper may start a turn
// holds that level on a lease of its own: past the first turn's lease, the
// chat still reads at that level only.
func TestASecondTurnAtTheSameLevelHoldsItsOwnLease(t *testing.T) {
	h := newHeldLevelFlow(t)
	h.shift.Store(int64(messageTurnWakeLease - 5*time.Minute))
	a2, _, _ := h.send(1)
	h.wakeOnce(t, a2)
	if len(h.helper.calls()) != 2 {
		t.Fatalf("A2's wake at the turn's own level was not offered: %d wakes", len(h.helper.calls()))
	}
	h.shift.Store(int64(messageTurnWakeLease + 10*time.Minute))
	h.full(t, "past the first turn's lease")
}
