package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
)

// A retried command call replays the answer its first call got:
// applications.thrift Call, "Equal key/body replays only after current
// authority/manifest recheck". Found 2026-11-23 beside the open fix
// (d8eacbaa51): a command call refused after its receipt was admitted, with
// its caller gone, left that receipt in flight until the runtime closed. A
// retry with the same key read unknown/receipt, and each such call held one
// of the caller's 16 in-flight receipts, after which every open and command
// call of that agent read unavailable/receipt. These tests run the runtime's
// applications@3 Call through its native client, the real Rights policy, the
// real Asks Book with the person-only once question, the durable receipt
// store and the owned application session.

type callReceived struct {
	result applications.CallResult
	err    error
}

// personCallFixture is the native gateway fixture whose note.read is an edit
// command: a caller that is no kept agent gets the person's once question for
// each call, with the Book's history readable.
func personCallFixture(t *testing.T) (*applicationV3GatewayFixture, *runtimeAsks, *asks.Book) {
	t.Helper()
	f := newApplicationV3GatewayFixture(t)
	f.manifest.Offers.Commands[0].Class = appmodel.CommandClassEdit
	f.description.Commands[0].Class = appmodel.CommandClassEdit
	a, book := firstUseBook(t)
	a.rights = f.g.policy
	f.g.asks = a
	a.keepAgentEnrollments(t.Context(), f.g.directory)
	return f, a, book
}

var personCall = appmodel.GatewayCall{Application: "fixture", Tool: "note.read", Arguments: `{}`, ExpectedRevision: "r1"}

// pendingCallQuestion is the person's once question the runtime admitted for
// the call that done answers, once it is up.
func pendingCallQuestion(t *testing.T, book *asks.Book, done <-chan callReceived) asks.Record {
	t.Helper()
	for deadline := time.Now().Add(openTestWait(t)); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		rows, _, err := book.ApplicationHistory()
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			if row.Pending() && row.Key == asks.ApplicationCommandOnceKey {
				return row
			}
		}
		select {
		case got := <-done:
			t.Fatalf("the call answered before it asked: %+v %v", got.result, got.err)
		default:
		}
	}
	t.Fatal("the call admitted no question")
	return asks.Record{}
}

// waitPendingCallQuestions waits until n once questions for calls are up.
func waitPendingCallQuestions(t *testing.T, book *asks.Book, n int) {
	t.Helper()
	for deadline := time.Now().Add(openTestWait(t)); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		rows, _, err := book.ApplicationHistory()
		if err != nil {
			t.Fatal(err)
		}
		up := 0
		for _, row := range rows {
			if row.Pending() && row.Key == asks.ApplicationCommandOnceKey {
				up++
			}
		}
		if up >= n {
			return
		}
	}
	t.Fatalf("%d call questions did not come up", n)
}

func answerCall(t *testing.T, a *runtimeAsks, id, option string) {
	t.Helper()
	if _, state, err := a.book.AnswerApplicationScopedAuthorized(id, option, func(r asks.Record, scope string) error {
		if scope != a.scope || r.ID != id {
			return errors.New("operator fixture scope")
		}
		return nil
	}); err != nil || state != "answered" {
		t.Fatalf("person's %s: %s %v", option, state, err)
	}
}

func waitCall(t *testing.T, done <-chan callReceived) callReceived {
	t.Helper()
	select {
	case got := <-done:
		return got
	case <-time.After(openTestWait(t)):
		t.Fatal("the call did not finish")
		return callReceived{}
	}
}

// waitCallRecords waits until the gateway finished n calls: each writes its
// call record after it settled its receipt.
func waitCallRecords(t *testing.T, f *applicationV3GatewayFixture, n int) {
	t.Helper()
	for deadline := time.Now().Add(openTestWait(t)); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		f.mu.Lock()
		got := len(f.records)
		f.mu.Unlock()
		if got >= n {
			return
		}
	}
	t.Fatalf("the gateway did not finish %d calls", n)
}

func callRecords(f *applicationV3GatewayFixture) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.records)
}

// refusedCallAnswer reports whether r is a command refusal the application
// never ran.
func refusedCallAnswer(r applications.CallResult) bool {
	return r.Outcome == applications.OutcomeApplied && r.Answer != nil && r.Answer.Result != nil && r.Answer.Result.Outcome != appmodel.CommandOutcomeApplied
}

// retryCall retries the call under key twice and returns the answer both
// retries read. Neither retry asks the person or reaches the application.
func retryCall(t *testing.T, f *applicationV3GatewayFixture, book *asks.Book, caller *applications.ApplicationsClient, key string, call appmodel.GatewayCall) applications.CallResult {
	t.Helper()
	history, _, err := book.ApplicationHistory()
	if err != nil {
		t.Fatal(err)
	}
	effects := f.effects.Load()
	var first []byte
	var answer applications.CallResult
	for attempt := range 2 {
		again, err := caller.Call(key, call)
		if err != nil {
			t.Fatalf("retry %d of %s: %v", attempt, key, err)
		}
		if got := applications.EncodeCallResult(&again); first == nil {
			first, answer = got, again
		} else if !bytes.Equal(got, first) {
			t.Fatalf("retry %d of %s read %s, the retry before %s", attempt, key, got, first)
		}
	}
	after, _, err := book.ApplicationHistory()
	if err != nil || len(after) != len(history) {
		t.Fatalf("the retry of %s asked the person again: %d records, then %d, %v", key, len(history), len(after), err)
	}
	for _, row := range after {
		if row.Pending() {
			t.Fatalf("the retry of %s left a question up: %+v", key, row)
		}
	}
	if f.effects.Load() != effects {
		t.Fatalf("the retry of %s reached the application", key)
	}
	return answer
}

// The person's Not now refuses the call; a caller that leaves before the
// person answers gets its call refused. A retry with the same key reads that
// refusal, asks nothing and runs nothing; the caller's current rights decide
// before the replay.
func TestApplicationV3CallRetryReplaysRefusedCall(t *testing.T) {
	f, a, book := personCallFixture(t)
	call := personCall
	call.Instance = f.instance
	caller := f.client(openTestWait(t))

	// Not now. The call names no key of its own, and its answer carries the
	// key the gateway gave it.
	key := receiptKey(500, time.Now())
	done := make(chan callReceived, 1)
	go func() { r, err := caller.Call(key, call); done <- callReceived{r, err} }()
	answerCall(t, a, pendingCallQuestion(t, book, done).ID, "refuse")
	first := waitCall(t, done)
	if first.err != nil || !refusedCallAnswer(first.result) || first.result.Answer.Result.Outcome != appmodel.CommandOutcomeRefused || first.result.Answer.Result.IdempotencyKey == "" {
		t.Fatalf("Not now: %+v %v", first.result, first.err)
	}
	if again := retryCall(t, f, book, caller, key, call); !bytes.Equal(applications.EncodeCallResult(&again), applications.EncodeCallResult(&first.result)) {
		t.Fatalf("the retry of the refused call read %+v, first %+v", again, first.result)
	}

	// The caller leaves while the question is up.
	left := receiptKey(501, time.Now())
	before := callRecords(f)
	done = make(chan callReceived, 1)
	leave, leaves := context.WithCancel(t.Context())
	go func() { r, err := f.leaving(leave).Call(left, call); done <- callReceived{r, err} }()
	pendingCallQuestion(t, book, done)
	leaves()
	if got := waitCall(t, done); got.err == nil {
		t.Fatalf("a caller that left got an answer: %+v", got.result)
	}
	waitCallRecords(t, f, before+1)
	if again := retryCall(t, f, book, caller, left, call); !refusedCallAnswer(again) || again.Answer.Result.Outcome != appmodel.CommandOutcomeRefused || again.Answer.Result.IdempotencyKey == "" {
		t.Fatalf("the retry of the call its caller left read %+v", again)
	}

	// A manifest change refuses the replay.
	f.failAuthority.Store(true)
	if changed, err := caller.Call(left, call); err != nil || changed.Outcome != applications.OutcomeForbidden || changed.Reason != "rights" {
		t.Fatalf("a retry after the manifest changed replayed: %+v %v", changed, err)
	}
	f.failAuthority.Store(false)
	// A stored deny on the class is decided before any replay.
	if err := f.g.policy.policy.Set(f.subject, "abstraction.facade/command.edit", "app:fixture", false); err != nil {
		t.Fatal(err)
	}
	if blocked, err := caller.Call(left, call); err != nil || blocked.Answer == nil || blocked.Answer.Result == nil || blocked.Answer.Result.Outcome != appmodel.CommandOutcomeNotPermitted {
		t.Fatalf("a blocked caller's retry replayed: %+v %v", blocked, err)
	}
	if f.effects.Load() != 0 {
		t.Fatalf("a refused call reached the application: effects%d", f.effects.Load())
	}
}

// More calls than the caller's in-flight receipts are refused, each after its
// receipt was admitted. Every refusal settles its receipt: each retry reads
// its refusal, and the caller's next call is still admitted and runs once
// after the person's Allow.
func TestApplicationV3CallRefusalsSettleTheirReceipts(t *testing.T) {
	f, a, book := personCallFixture(t)
	call := personCall
	call.Instance = f.instance
	caller := f.client(openTestWait(t))
	n := 0
	// Batches of eight stay inside the caller's 16 in-flight receipts while
	// they wait together.
	for range 3 {
		keys := make([]string, 8)
		before := callRecords(f)
		leave, leaves := context.WithCancel(t.Context())
		var wg sync.WaitGroup
		for i := range keys {
			keys[i] = receiptKey(600+n, time.Now())
			n++
			wg.Add(1)
			go func(key string) {
				defer wg.Done()
				if got, err := f.leaving(leave).Call(key, call); err == nil {
					t.Errorf("call %s answered its caller that left: %+v", key, got)
				}
			}(keys[i])
		}
		// The callers leave once every call's question is up.
		waitPendingCallQuestions(t, book, len(keys))
		leaves()
		wg.Wait()
		waitCallRecords(t, f, before+len(keys))
		for _, key := range keys {
			if again := retryCall(t, f, book, caller, key, call); !refusedCallAnswer(again) {
				t.Fatalf("the retry of %s read %+v", key, again)
			}
		}
	}
	if f.effects.Load() != 0 {
		t.Fatalf("a refused call reached the application: effects%d", f.effects.Load())
	}
	key := receiptKey(700, time.Now())
	done := make(chan callReceived, 1)
	go func() { r, err := caller.Call(key, call); done <- callReceived{r, err} }()
	answerCall(t, a, pendingCallQuestion(t, book, done).ID, "once")
	got := waitCall(t, done)
	if got.err != nil || got.result.Outcome != applications.OutcomeApplied || got.result.Answer == nil || got.result.Answer.Result == nil || got.result.Answer.Result.Outcome != appmodel.CommandOutcomeApplied || f.effects.Load() != 1 {
		t.Fatalf("the call after %d refusals: %+v %v effects%d", n, got.result, got.err, f.effects.Load())
	}
}

// The application's own refusal is its answer. Its retry replays it while the
// caller holds the class's right, and after the right is withdrawn the retry
// reads the authorization's refusal.
func TestApplicationV3CallRetryOfTheApplicationsRefusalIsAuthorized(t *testing.T) {
	f := newApplicationV3GatewayFixture(t)
	f.mu.Lock()
	f.answer = func(name string, _ json.RawMessage) []byte {
		if name != "note.read" {
			return nil
		}
		f.effects.Add(1)
		raw, _ := appmodel.ToJSON(&appmodel.CommandResult{Outcome: appmodel.CommandOutcomeRefused, Reason: "application"})
		return raw
	}
	f.mu.Unlock()
	call := appmodel.GatewayCall{Application: "fixture", Instance: f.instance, Tool: "note.read", Arguments: `{}`}
	key := receiptKey(800, time.Now())
	first, err := f.c.Call(key, call)
	if err != nil || !refusedCallAnswer(first) || first.Answer.Result.Reason != "application" || f.effects.Load() != 1 {
		t.Fatalf("the application's refusal: %+v %v effects%d", first, err, f.effects.Load())
	}
	again, err := f.c.Call(key, call)
	if err != nil || !bytes.Equal(applications.EncodeCallResult(&again), applications.EncodeCallResult(&first)) {
		t.Fatalf("the retry of the application's refusal read %+v %v", again, err)
	}
	if err := f.g.policy.policy.Revoke(f.subject, "abstraction.facade/command.read", "app:fixture"); err != nil {
		t.Fatal(err)
	}
	withdrawn, err := f.c.Call(key, call)
	if err != nil || withdrawn.Answer == nil || withdrawn.Answer.Result == nil || withdrawn.Answer.Result.Reason == "application" || f.effects.Load() != 1 {
		t.Fatalf("the application's refusal replayed without the caller's right: %+v %v", withdrawn, err)
	}
}
