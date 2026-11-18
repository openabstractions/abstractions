package main

import (
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
)

// A retried open replays the answer its first call got: applications.thrift
// Activate, "Equal key/body replays". Found 2026-11-23 while diagnosing the
// serve open-gateway tests: an open refused or parked after its receipt was
// admitted left that receipt in flight until the runtime closed. A retry with
// the same key read unknown/receipt, and each such open held one of the
// caller's 16 in-flight receipts, after which every open and command call of
// that agent read unavailable/receipt. These tests run the runtime's
// applications@3 Activate through its native client, the real Rights policy,
// the real Asks Book, the durable receipt store and the real agent
// enrollment owner, with the runtime running throughout.

// sameOpenAnswer reports whether a replayed answer is the first answer.
func sameOpenAnswer(a, b applications.ActivationResult) bool {
	return a.Outcome == b.Outcome && a.Reason == b.Reason && a.Instance == b.Instance && a.Started == b.Started &&
		a.Title == b.Title
}

// The person's Not now refuses the open with consent; the retry reads the
// same refusal, asks nothing and starts nothing.
func TestApplicationV3OpenRetryReplaysRefusedOpen(t *testing.T) {
	f, permission := agentOpenFixture(t, appmodel.CommandClassReveal, true)
	launches, starts := stopFixture(f)
	caller := f.client(openTestWait(t))
	key := receiptKey(300, time.Now())
	done, question := beginOpenKey(t, f, permission, key, caller)
	answerOpen(t, permission, question.ID, "refuse")
	first := waitOpen(t, done)
	if first.err != nil || first.result.Outcome != applications.ActivationOutcomeForbidden || first.result.Reason != "consent" {
		t.Fatalf("Not now: %+v %v", first.result, first.err)
	}
	history, _, err := permission.a.book.ApplicationHistory()
	if err != nil {
		t.Fatal(err)
	}
	for attempt := range 2 {
		again, err := caller.Activate(key, openRequest)
		if err != nil || !sameOpenAnswer(again, first.result) {
			t.Fatalf("retry %d of the refused open read %+v %v, first %+v", attempt, again, err, first.result)
		}
	}
	after, _, err := permission.a.book.ApplicationHistory()
	if err != nil || len(after) != len(history) || len(pendingApplicationQuestions(t, permission)) != 0 {
		t.Fatalf("the retry asked the person again: %d records, then %d, %v", len(history), len(after), err)
	}
	if launches.Load() != 0 || starts.Load() != 0 {
		t.Fatalf("a retried refusal reached the start path: launches%d starts%d", launches.Load(), starts.Load())
	}
	// The caller's current rights decide before any replay: after the
	// person's Block the same key reads forbidden/blocked.
	if err := permission.a.rights.policy.Set(f.subject, ActionApplicationActivate, "app:fixture", false); err != nil {
		t.Fatal(err)
	}
	if blocked, err := caller.Activate(key, openRequest); err != nil || blocked.Outcome != applications.ActivationOutcomeForbidden || blocked.Reason != "blocked" {
		t.Fatalf("a blocked caller's retry replayed: %+v %v", blocked, err)
	}
}

// An open whose wait ends before the person answers is parked with its
// question and handle; the retry reads the same question and handle and
// raises no second question. The person's later Allow still opens it once.
func TestApplicationV3OpenRetryReplaysParkedOpen(t *testing.T) {
	run := openLaterFixture(t)
	f, permission := run.f, run.permission
	caller := f.client(openTestWait(t))
	key := receiptKey(301, time.Now())
	open := applications.OpenRequest{Request: openRequest}
	first, err := caller.Open(key, open)
	if err != nil || first.Result.Outcome != applications.ActivationOutcomeNotReady || first.Result.Reason != "consent" || first.Question == "" || first.Handle == "" {
		t.Fatalf("the parked open: %+v %v", first, err)
	}
	for attempt := range 2 {
		again, err := caller.Open(key, open)
		if err != nil || !sameOpenAnswer(again.Result, first.Result) || again.Question != first.Question || again.Handle != first.Handle {
			t.Fatalf("retry %d of the parked open read %+v %v, first %+v", attempt, again, err, first)
		}
	}
	// The published Activate replays the same answer in its 0.8.0 shape.
	if again, err := caller.Activate(key, openRequest); err != nil || !sameOpenAnswer(again, first.Result) {
		t.Fatalf("an Activate retry of the parked open read %+v %v, first %+v", again, err, first)
	}
	if pending := pendingApplicationQuestions(t, permission); len(pending) != 1 || pending[0].ID != first.Question || run.launches.Load() != 0 {
		t.Fatalf("the retry changed the parked question: %d pending, launches%d", len(pending), run.launches.Load())
	}
	answerOpen(t, permission, first.Question, "once")
	select {
	case note := <-run.notes:
		if note.Handle != first.Handle {
			t.Fatalf("the Allow performed another open: %+v", note)
		}
	case <-time.After(openTestWait(t)):
		t.Fatal("the parked open was not performed after the Allow")
	}
	if launches := run.launches.Load(); launches != 1 {
		t.Fatalf("the Allow performed the parked open %d times", launches)
	}
}

// An agent may not open a verb whose question follows the start. Each such
// refusal settles its receipt: more refusals than the caller's in-flight
// receipts all read forbidden/rights, their retries replay it, and the
// caller's next open is still admitted.
func TestApplicationV3OpenRefusalsSettleTheirReceipts(t *testing.T) {
	f, permission := agentOpenFixture(t, appmodel.CommandClassDestroy, true)
	caller := f.client(openTestWait(t))
	for n := range 20 {
		key := receiptKey(400+n, time.Now())
		for attempt := range 2 {
			result, err := caller.Activate(key, openRequest)
			if err != nil || result.Outcome != applications.ActivationOutcomeForbidden || result.Reason != "rights" {
				t.Fatalf("open %d attempt %d: %+v %v", n, attempt, result, err)
			}
		}
	}
	if f.effects.Load() != 0 || len(pendingApplicationQuestions(t, permission)) != 0 {
		t.Fatalf("a refused open reached the application or asked: effects%d", f.effects.Load())
	}
}
