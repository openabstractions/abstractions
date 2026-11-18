//go:build windows

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// newNoTurnWakeFlow is the example integration with wake on for the sender,
// its start permit allowed, and the message store on the test clock. The
// first message is sent and its start is waiting for its first wake.
func newNoTurnWakeFlow(t *testing.T, answer string) (*exampleWakeFlow, string, *messageRecord) {
	t.Helper()
	return newNoTurnWakeFlowOf(t, answer, newExampleWakeFlow(t, ""))
}

// newNoTurnWakeFlowOf is newNoTurnWakeFlow on the wake flow f.
func newNoTurnWakeFlowOf(t *testing.T, answer string, f *exampleWakeFlow) (*exampleWakeFlow, string, *messageRecord) {
	t.Helper()
	f.store.now = func() time.Time { return time.Now().Add(time.Duration(f.later.Load())) }
	if err := f.policy.policy.Set(rights.Subject{Account: f.run.d.owner, Program: identity.NormalizeSubjectProgram(f.program)}, grants.ApplicationMessageFullToolsAction, "app:"+f.actor.Application, true); err != nil {
		t.Fatal(err)
	}
	resource := ""
	f.h.messageRights.firstUse = func(_ context.Context, _ rights.Subject, _ func() asks.Publisher, _, target string) string {
		resource = target
		return "pending"
	}
	key, r, _ := f.send(0)
	if err := f.h.progressMessageStartSettled(f.run.ctx, key, r); err != nil {
		t.Fatal(err)
	}
	if resource == "" {
		t.Fatal("no start permit asked")
	}
	if err := f.policy.policy.Set(rights.Subject{Account: f.actor.Account, Program: f.actor.Program}, grants.ApplicationMessageStartAction, resource, true); err != nil {
		t.Fatal(err)
	}
	f.helper.mu.Lock()
	f.helper.answer = answer
	f.helper.mu.Unlock()
	return f, key, r
}

// wakeOnce runs the message's start once and returns its record after it.
func (f *exampleWakeFlow) wakeOnce(t *testing.T, key string) *messageRecord {
	t.Helper()
	r, err := f.store.readRecord(f.run.ctx, key)
	if err != nil || r == nil {
		t.Fatal(r, err)
	}
	if err := f.h.progressMessageStartSettled(f.run.ctx, key, r); err != nil && !errors.Is(err, errMessageStartLater) {
		t.Fatal(err)
	}
	r, err = f.store.readRecord(f.run.ctx, key)
	if err != nil || r == nil || r.Start == nil {
		t.Fatal(r, err)
	}
	return r
}

// gap is how far the start's next time lies from the test clock now.
func (f *exampleWakeFlow) gap(r *messageRecord) time.Duration {
	return time.Duration(r.Start.Again-f.store.now().UnixMilli()) * time.Millisecond
}

// within reports whether got is want, give or take the time one wake took.
func within(got, want time.Duration) bool {
	return got <= want && got > want-time.Minute
}

func TestNotStartedWakeDoublesItsGap(t *testing.T) {
	f, key, _ := newNoTurnWakeFlow(t, "unavailable:not_started")
	for i, want := range []time.Duration{4 * time.Minute, 8 * time.Minute, 16 * time.Minute} {
		r := f.wakeOnce(t, key)
		if got := len(f.helper.calls()); got != i+1 {
			t.Fatalf("wake %d: %d calls", i+1, got)
		}
		if r.Start.State != "unknown" || r.Start.Tries != 0 || !within(f.gap(r), want) {
			t.Fatalf("after wake %d: %+v, gap %s, want %s", i+1, r.Start, f.gap(r), want)
		}
		raw, _ := os.ReadFile(filepath.Join(f.run.d.dir, applicationMessageStartsFile))
		if starts, err := decodeApplicationMessageStarts(raw); err == nil {
			for _, held := range starts.Reservations {
				if held.Attempt == r.Start.Attempt || strings.HasPrefix(held.Message, key) {
					t.Fatalf("wake %d holds an hourly start: %+v", i+1, held)
				}
			}
		}
		// Before its time the start waits, and the progress loop arms its
		// one timer at that time: no failed attempt, no earlier retry.
		if again := f.wakeOnce(t, key); len(f.helper.calls()) != i+1 || again.Start.Again != r.Start.Again {
			t.Fatalf("a wake before its time: %d calls, %+v", len(f.helper.calls()), again.Start)
		}
		due := messageProgressDeadlines{answer: map[messageExpiryIdentity]int64{}, forward: map[messageExpiryIdentity]int64{}, retry: map[messageExpiryIdentity]messageProgressRetry{},
			verify: map[messageExpiryIdentity]messageProgressRetry{}, forwardRetry: map[messageExpiryIdentity]int{}, waitingStart: map[messageExpiryIdentity]string{}}
		if err := f.h.reconcileMessageChanges(f.run.ctx, []messagePointer{{Key: key, Token: r.Token}}, &due, map[messageExpiryIdentity]int{}); err != nil {
			t.Fatalf("the loop read a waiting start as a failure: %v", err)
		}
		if retry := due.retry[messageExpiryIdentity{key, r.Token}]; retry.at != r.Start.Again {
			t.Fatalf("the loop's timer for the start: %+v, want %d", retry, r.Start.Again)
		}
		f.later.Add(int64(want))
	}
}

// A helper that was broken for long and is announced again after its repair
// gets its waiting message at once. One that announces itself and fails
// again stays at its gap.
func TestPresenceChangeStartsAnUnreachedWakeOnce(t *testing.T) {
	f, key, _ := newNoTurnWakeFlow(t, "")
	f.helper.mu.Lock()
	f.helper.sessionErr = fmt.Errorf("integration: start: %w", context.DeadlineExceeded)
	f.helper.mu.Unlock()
	var r *messageRecord
	for range messageProgressRetryDoublings + 2 {
		r = f.wakeOnce(t, key)
		f.later.Add(int64(f.gap(r) + messageExpiryRetry))
	}
	r = f.wakeOnce(t, key)
	if f.gap(r) < 5*time.Minute {
		t.Fatalf("the broken helper's gap: %s, want minutes: %+v", f.gap(r), r.Start)
	}
	id := messageExpiryIdentity{key, r.Token}
	f.h.startAtPresenceChange(id)
	r = f.wakeOnce(t, key)
	if r.Start.State != "unknown" || r.Start.Unreached != 1 || f.gap(r) > messageExpiryRetry {
		t.Fatalf("the presence change after a failure: %+v, gap %s", r.Start, f.gap(r))
	}
	f.later.Add(int64(f.gap(r) + messageExpiryRetry))
	r = f.wakeOnce(t, key)
	f.h.startAtPresenceChange(messageExpiryIdentity{key, r.Token})
	if again := f.wakeOnce(t, key); again.Start.Again != r.Start.Again {
		t.Fatalf("a second presence change of a still broken helper moved its gap: %d, want %d", again.Start.Again, r.Start.Again)
	}
	f.later.Add(int64(f.gap(r) + messageExpiryRetry))
	f.helper.mu.Lock()
	f.helper.sessionErr = nil
	f.helper.mu.Unlock()
	if r := f.wakeOnce(t, key); r.Start.State != "ready" {
		t.Fatalf("the wake after the repair: %+v", r.Start)
	}
	f2, key2, _ := newNoTurnWakeFlow(t, "")
	f2.helper.mu.Lock()
	f2.helper.sessionErr = fmt.Errorf("integration: start: %w", context.DeadlineExceeded)
	f2.helper.mu.Unlock()
	for range messageProgressRetryDoublings + 2 {
		r = f2.wakeOnce(t, key2)
		f2.later.Add(int64(f2.gap(r) + messageExpiryRetry))
	}
	r = f2.wakeOnce(t, key2)
	f2.helper.mu.Lock()
	f2.helper.sessionErr = nil
	f2.helper.mu.Unlock()
	f2.h.startAtPresenceChange(messageExpiryIdentity{key2, r.Token})
	if r := f2.wakeOnce(t, key2); r.Start.State != "ready" || r.Start.Unreached != 0 {
		t.Fatalf("the repaired helper's message after its announcement: %+v", r.Start)
	}
}

func TestPresenceChangeWakesABusyChatAtOnce(t *testing.T) {
	f, key, _ := newNoTurnWakeFlow(t, "unavailable:busy")
	r := f.wakeOnce(t, key)
	if !within(f.gap(r), 4*time.Minute) {
		t.Fatalf("the busy wake's gap: %s", f.gap(r))
	}
	f.h.startAtPresenceChange(messageExpiryIdentity{key, r.Token})
	f.wakeOnce(t, key)
	if got := len(f.helper.calls()); got != 2 {
		t.Fatalf("the presence change woke %d times", got)
	}
	// The presence change started the chat's gap again from its first step.
	if r := f.wakeOnce(t, key); !within(f.gap(r), 4*time.Minute) {
		t.Fatalf("the gap after a presence change: %s", f.gap(r))
	}
}

func TestNewMessageResetsTheNotStartedGap(t *testing.T) {
	f, key, _ := newNoTurnWakeFlow(t, "unavailable:not_started")
	f.wakeOnce(t, key)
	f.later.Add(int64(4 * time.Minute))
	if r := f.wakeOnce(t, key); !within(f.gap(r), 8*time.Minute) {
		t.Fatalf("the second gap: %s", f.gap(r))
	}
	f.later.Add(int64(time.Minute))
	next, _, _ := f.send(1)
	if r := f.wakeOnce(t, next); !within(f.gap(r), 4*time.Minute) {
		t.Fatalf("the gap after a new message: %s", f.gap(r))
	}
}

func TestNotStartedChatAnswersReceiverClosed(t *testing.T) {
	f, key, r := newNoTurnWakeFlow(t, "unavailable:not_started")
	f.wakeOnce(t, key)
	receiver := &messagesReceiver{host: f.h, ctx: f.run.ctx}
	sent := func() msg.SendResult {
		return receiver.projectSendReceipt(msg.SendResult{Outcome: msg.OutcomeSent, MessageID: r.ID, ContextID: r.ContextID})
	}
	if got := sent(); got.Reason != "receiver_closed" || got.ReceiverWatching {
		t.Fatalf("a send to a chat whose wake started no turn: %+v", got)
	}
	f.helper.mu.Lock()
	f.helper.answer = ""
	f.helper.mu.Unlock()
	f.later.Add(int64(4 * time.Minute))
	if r := f.wakeOnce(t, key); r.Start.State != "ready" {
		t.Fatalf("the accepted wake: %+v", r.Start)
	}
	if got := sent(); got.Reason == "receiver_closed" {
		t.Fatalf("an accepted wake left receiver_closed: %+v", got)
	}
	if _, err := os.Stat(f.store.chatAgainPath(r.Actor.Account, r.Receiver, f.chat)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the accepted wake kept the chat's count file: %v", err)
	}
}

// A wake whose helper did not get ready in time started no turn: it counts
// no try and runs again within seconds, growing only while it keeps failing.
// Its tries add nothing to the gap of a later busy wake.
func TestUnreachedWakeTriesAgainSoon(t *testing.T) {
	f, key, _ := newNoTurnWakeFlow(t, "")
	f.helper.mu.Lock()
	f.helper.sessionErr = fmt.Errorf("integration: start: %w", context.DeadlineExceeded)
	f.helper.mu.Unlock()
	for i, want := range []time.Duration{time.Second, 2 * time.Second, 4 * time.Second} {
		r := f.wakeOnce(t, key)
		if r.Start.State != "unknown" || r.Start.Tries != 0 || f.gap(r) > want || f.gap(r) <= 0 {
			t.Fatalf("after unreached wake %d: %+v, gap %s, want at most %s", i+1, r.Start, f.gap(r), want)
		}
		f.later.Add(int64(want))
	}
	f.helper.mu.Lock()
	f.helper.sessionErr = nil
	f.helper.answer = "unavailable:busy"
	f.helper.mu.Unlock()
	if r := f.wakeOnce(t, key); !within(f.gap(r), 4*time.Minute) {
		t.Fatalf("a busy wake after unreached ones: gap %s, want 4m", f.gap(r))
	}
	f.later.Add(int64(4 * time.Minute))
	f.helper.mu.Lock()
	f.helper.answer = ""
	f.helper.mu.Unlock()
	if r := f.wakeOnce(t, key); r.Start.State != "ready" || len(f.helper.calls()) != 2 {
		t.Fatalf("the wake after the helper came back: %+v, %d calls", r.Start, len(f.helper.calls()))
	}
}

// A helper that never gets ready in time is tried within seconds while the
// retry distance grows to its cap, then at the woken turn's doubling gap.
func TestUnreachedWakeThatNeverGetsReadyBacksOff(t *testing.T) {
	f, key, _ := newNoTurnWakeFlow(t, "")
	f.helper.mu.Lock()
	f.helper.sessionErr = fmt.Errorf("integration: start: %w", context.DeadlineExceeded)
	f.helper.mu.Unlock()
	for i := range messageProgressRetryDoublings + 1 {
		r := f.wakeOnce(t, key)
		want := messageExpiryRetry << i
		if r.Start.State != "unknown" || r.Start.Unreached != i+1 || f.gap(r) > want || f.gap(r) <= 0 {
			t.Fatalf("after unreached wake %d: %+v, gap %s, want at most %s", i+1, r.Start, f.gap(r), want)
		}
		f.later.Add(int64(want))
	}
	for i, want := range []time.Duration{4 * time.Minute, 8 * time.Minute, 16 * time.Minute} {
		r := f.wakeOnce(t, key)
		if r.Start.State != "unknown" || r.Start.Tries != 0 || !within(f.gap(r), want) {
			t.Fatalf("after capped unreached wake %d: %+v, gap %s, want %s", i+1, r.Start, f.gap(r), want)
		}
		f.later.Add(int64(want))
	}
}

// A helper that is off, fails to load or ends at its start every time is
// not tried again in seconds: its wakes keep the woken turn's gap.
func TestHelperFailingAtStartKeepsTheWokenGap(t *testing.T) {
	f, key, _ := newNoTurnWakeFlow(t, "")
	f.helper.mu.Lock()
	f.helper.sessionErr = errors.New("integration: instance ended")
	f.helper.mu.Unlock()
	for i, want := range []time.Duration{4 * time.Minute, 8 * time.Minute, 16 * time.Minute} {
		r := f.wakeOnce(t, key)
		if r.Start.State != "unknown" || !within(f.gap(r), want) {
			t.Fatalf("after failed start %d: %+v, gap %s, want %s", i+1, r.Start, f.gap(r), want)
		}
		f.later.Add(int64(want))
	}
}

// A wake the helper received but answered too late may have started its
// turn: it keeps the woken turn's gap, so the chat gets one turn, not two.
func TestLateWakeAnswerKeepsTheWokenGap(t *testing.T) {
	f, key, _ := newNoTurnWakeFlow(t, "")
	f.helper.mu.Lock()
	f.helper.late = true
	f.helper.mu.Unlock()
	r := f.wakeOnce(t, key)
	if len(f.helper.calls()) != 1 || r.Start.Tries != 1 || !within(f.gap(r), 4*time.Minute) {
		t.Fatalf("after a late answer: %d calls, %+v, gap %s", len(f.helper.calls()), r.Start, f.gap(r))
	}
	f.later.Add(int64(time.Minute))
	if f.wakeOnce(t, key); len(f.helper.calls()) != 1 {
		t.Fatalf("a second wake within the gap: %d calls", len(f.helper.calls()))
	}
}
