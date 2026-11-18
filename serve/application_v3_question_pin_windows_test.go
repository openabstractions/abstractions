package main

import (
	"context"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// pinnedEdit starts a native caller's edit without a revision, which raises
// the person's once question, and answers the question after change runs.
func pinnedEdit(t *testing.T, n int, change func(*commandCallApp)) (*commandCallApp, *answererFixture, callReceived) {
	t.Helper()
	a, permission := newCommandCallAppFor(t, false, "read")
	done := make(chan callReceived, 1)
	go func() {
		r, err := a.f.c.Call(receiptKey(n, time.Now()), appmodel.GatewayCall{Application: "fixture", Instance: a.f.instance, Tool: "node.set_widget", Arguments: `{"node":"5","value":1}`})
		done <- callReceived{r, err}
	}()
	question := pendingCallQuestion(t, permission.a.book, done)
	change(a)
	answerCall(t, permission.a, question.ID, "once")
	return a, permission, waitCall(t, done)
}

// The person allows a call and the app is as it was when the question was
// raised: the call runs once at that revision.
func TestApplicationV3QuestionPinUnchangedAppRunsOnce(t *testing.T) {
	a, _, got := pinnedEdit(t, 720, func(*commandCallApp) {})
	sent := a.sent()
	if got.err != nil || got.result.Answer == nil || got.result.Answer.Result == nil || got.result.Answer.Result.Outcome != appmodel.CommandOutcomeApplied ||
		len(sent) != 1 || sent[0].invocation.ExpectedRevision != "r1" {
		t.Fatalf("allowed call at an unchanged app: %+v %v sent %+v", got.result, got.err, sent)
	}
}

// The app changes while the person decides: the allowed call reads stale,
// nothing reaches the app, and the person's saved permissions for the app
// stand.
func TestApplicationV3QuestionPinChangedAppReadsStale(t *testing.T) {
	a, permission, got := pinnedEdit(t, 721, func(a *commandCallApp) {
		a.mu.Lock()
		a.revision = "r9"
		a.mu.Unlock()
	})
	if got.err != nil || got.result.Answer == nil || got.result.Answer.Result == nil ||
		got.result.Answer.Result.Outcome != appmodel.CommandOutcomeStale || got.result.Answer.Result.Reason != "revision" {
		t.Fatalf("allowed call at a changed app: %+v %v", got.result, got.err)
	}
	if sent := a.sent(); len(sent) != 0 {
		t.Fatalf("the call reached the changed app: %+v", sent)
	}
	decision := permission.a.rights.decide(t.Context(), a.f.subject, "abstraction.facade/command.read", "app:fixture")
	if decision.Outcome != rights.DecisionOutcomePermitted {
		t.Fatalf("the saved Allow for the app was lost: %+v", decision)
	}
}

// The runtime stops while the question is open: the stop ends the caller's
// call, the question closes, and nothing reaches the app.
func TestApplicationV3QuestionPinStopBeforeTheAnswerRunsNothing(t *testing.T) {
	a, permission := newCommandCallAppFor(t, false, "read")
	stopping, stop := context.WithCancel(t.Context())
	done := make(chan callReceived, 1)
	go func() {
		r, err := a.f.undated(stopping).Call(receiptKey(722, time.Now()), appmodel.GatewayCall{Application: "fixture", Instance: a.f.instance, Tool: "node.set_widget", Arguments: `{"node":"5","value":1}`})
		done <- callReceived{r, err}
	}()
	question := pendingCallQuestion(t, permission.a.book, done)
	stop()
	got := waitCall(t, done)
	if got.err == nil && got.result.Answer != nil && got.result.Answer.Result != nil && got.result.Answer.Result.Outcome == appmodel.CommandOutcomeApplied {
		t.Fatalf("a call whose runtime stopped was applied: %+v", *got.result.Answer.Result)
	}
	// The runtime sees the call end when its connection closes, after the
	// caller has returned.
	for deadline := time.Now().Add(openTestWait(t)); ; time.Sleep(5 * time.Millisecond) {
		record, found, err := permission.a.book.ApplicationRecord(question.ID)
		if err != nil {
			t.Fatal(err)
		}
		if !found || !record.Pending() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the question outlived its call: %+v", record)
		}
	}
	if sent := a.sent(); len(sent) != 0 {
		t.Fatalf("the call reached the app: %+v", sent)
	}
}

// A stale answer to a call the person allowed once is that call's answer: a
// retry with the same key reads it again and sends nothing, and a new call
// raises a new question.
func TestApplicationV3QuestionPinStaleKeepsTheOnceAnswer(t *testing.T) {
	a, permission := newCommandCallAppFor(t, false, "read")
	edit := appmodel.GatewayCall{Application: "fixture", Instance: a.f.instance, Tool: "node.set_widget", Arguments: `{"node":"5","value":1}`}
	key := receiptKey(723, time.Now())
	call := func(key string) <-chan callReceived {
		done := make(chan callReceived, 1)
		go func() {
			r, err := a.f.c.Call(key, edit)
			done <- callReceived{r, err}
		}()
		return done
	}
	done := call(key)
	question := pendingCallQuestion(t, permission.a.book, done)
	a.mu.Lock()
	a.revision = "r9"
	a.mu.Unlock()
	answerCall(t, permission.a, question.ID, "once")
	stale := func(got callReceived) bool {
		return got.err == nil && got.result.Answer != nil && got.result.Answer.Result != nil &&
			got.result.Answer.Result.Outcome == appmodel.CommandOutcomeStale
	}
	if got := waitCall(t, done); !stale(got) {
		t.Fatalf("allowed call at a changed app: %+v %v", got.result, got.err)
	}
	if got := waitCall(t, call(key)); !stale(got) {
		t.Fatalf("the retry used the once answer again: %+v %v", got.result, got.err)
	}
	if sent := a.sent(); len(sent) != 0 {
		t.Fatalf("the call reached the app: %+v", sent)
	}
	fresh := call(receiptKey(724, time.Now()))
	if again := pendingCallQuestion(t, permission.a.book, fresh); again.ID == question.ID {
		t.Fatal("a new call reused the answered question")
	} else {
		answerCall(t, permission.a, again.ID, "refuse")
	}
	waitCall(t, fresh)
}
