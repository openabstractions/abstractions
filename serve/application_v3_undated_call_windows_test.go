package main

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
)

// A caller that states no time limit describes, lists and calls through the
// runtime's applications@3 host: the call ends with the caller, not with a
// number of the runtime's.
func TestApplicationV3UndatedCallerDescribesListsAndCalls(t *testing.T) {
	f := newApplicationV3GatewayFixture(t)
	caller := f.undated(t.Context())
	described, err := caller.Describe(appmodel.ApplicationsQuery{Application: "fixture"})
	if err != nil || described.Outcome != applications.OutcomePage {
		t.Fatalf("Describe without a time limit: %+v %v", described, err)
	}
	listed, err := caller.Commands(appmodel.CommandsQuery{Application: "fixture", Instance: f.instance})
	if err != nil || listed.Outcome != applications.OutcomePage || listed.Answer == nil || len(listed.Answer.Commands) == 0 {
		t.Fatalf("Commands without a time limit: %+v %v", listed, err)
	}
	call := personCall
	call.Instance = f.instance
	called, err := caller.Call(receiptKey(700, time.Now()), call)
	if err != nil || called.Outcome != applications.OutcomeApplied || called.Answer == nil || called.Answer.Result == nil || called.Answer.Result.Outcome != appmodel.CommandOutcomeApplied {
		t.Fatalf("Call without a time limit: %+v %v", called, err)
	}
}

// holdCommand makes the fixture application leave note.read unanswered.
func holdCommand(f *applicationV3GatewayFixture) (held chan struct{}, release chan struct{}) {
	return holdTool(f, "note.read", nil)
}

// holdTool makes the fixture application leave each call of tool
// unanswered while it still answers its startup and every other tool: held
// receives each held call, and once release closes a held call is answered
// with after (nil for the fixture's own answer). Activation, wake and
// command tests share it.
func holdTool(f *applicationV3GatewayFixture, tool string, after []byte) (held chan struct{}, release chan struct{}) {
	held, release = make(chan struct{}, 64), make(chan struct{})
	f.mu.Lock()
	f.answer = func(name string, _ json.RawMessage) []byte {
		if name != tool {
			return nil
		}
		held <- struct{}{}
		<-release
		return after
	}
	f.mu.Unlock()
	return held, release
}

// An undated call of a command that never answers ends when its caller
// leaves, and the application's session serves the next call.
func TestApplicationV3UndatedCallEndsWhenItsCallerLeaves(t *testing.T) {
	f := newApplicationV3GatewayFixture(t)
	held, release := holdCommand(f)
	call := personCall
	call.Instance = f.instance
	leave, stop := context.WithCancel(t.Context())
	done := make(chan callReceived, 1)
	go func() {
		r, err := f.undated(leave).Call(receiptKey(701, time.Now()), call)
		done <- callReceived{r, err}
	}()
	waitSignal(t, held, "the call never reached the application")
	stop()
	got := waitCall(t, done)
	if got.err == nil && got.result.Answer != nil && got.result.Answer.Result != nil && got.result.Answer.Result.Outcome == appmodel.CommandOutcomeApplied {
		t.Fatalf("a call whose caller left was applied: %+v", *got.result.Answer.Result)
	}
	close(release)
	f.mu.Lock()
	f.answer = nil
	f.mu.Unlock()
	next, err := f.undated(t.Context()).Commands(appmodel.CommandsQuery{Application: "fixture", Instance: f.instance})
	if err != nil || next.Outcome != applications.OutcomePage {
		t.Fatalf("the session served no call after the caller left: %+v %v", next, err)
	}
}

// An undated call ends when the application's host goes away mid-call.
func TestApplicationV3UndatedCallEndsWithTheApplicationHost(t *testing.T) {
	f := newApplicationV3GatewayFixture(t)
	held, release := holdCommand(f)
	defer close(release)
	call := personCall
	call.Instance = f.instance
	done := make(chan callReceived, 1)
	go func() {
		r, err := f.undated(t.Context()).Call(receiptKey(702, time.Now()), call)
		done <- callReceived{r, err}
	}()
	waitSignal(t, held, "the call never reached the application")
	f.server.Close()
	got := waitCall(t, done)
	// The gateway answers; the command's own result says it did not apply.
	if got.err == nil && got.result.Answer != nil && got.result.Answer.Result != nil && got.result.Answer.Result.Outcome == appmodel.CommandOutcomeApplied {
		t.Fatalf("a call whose application host went away was applied: %+v", *got.result.Answer.Result)
	}
}

// The person's question for an undated call stays while its caller waits and
// closes when the caller leaves.
func TestApplicationV3UndatedCallQuestionClosesWhenItsCallerLeaves(t *testing.T) {
	f, _, book := personCallFixture(t)
	call := personCall
	call.Instance = f.instance
	leave, stop := context.WithCancel(t.Context())
	done := make(chan callReceived, 1)
	go func() {
		r, err := f.undated(leave).Call(receiptKey(703, time.Now()), call)
		done <- callReceived{r, err}
	}()
	question := pendingCallQuestion(t, book, done)
	stop()
	waitCall(t, done)
	for deadline := time.Now().Add(openTestWait(t)); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		rows, _, err := book.ApplicationHistory()
		if err != nil {
			t.Fatal(err)
		}
		open := false
		for _, row := range rows {
			if row.ID == question.ID && row.Pending() {
				open = true
			}
		}
		if !open {
			if f.effects.Load() != 0 {
				t.Fatal("the call ran after its caller left")
			}
			return
		}
	}
	t.Fatal("the question stayed open after its caller left")
}

func waitSignal(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(openTestWait(t)):
		t.Fatal(what)
	}
}

// fillPlaces starts as many undated calls of the held command as the
// applications host has places, under leave, and waits until every place is
// held. It returns the calls' answers.
func fillPlaces(t *testing.T, f *applicationV3GatewayFixture, leave context.Context, first int) (int, chan callReceived) {
	t.Helper()
	places := cap(f.host.slots)
	call := personCall
	call.Instance = f.instance
	done := make(chan callReceived, places)
	for i := range places {
		go func() {
			r, err := f.undated(leave).Call(receiptKey(first+i, time.Now()), call)
			done <- callReceived{r, err}
		}()
	}
	waitPlaces(t, f, places, "the undated calls never held every place")
	return places, done
}

// waitPlaces waits until the applications host holds want places.
func waitPlaces(t *testing.T, f *applicationV3GatewayFixture, want int, what string) {
	t.Helper()
	for deadline := time.Now().Add(openTestWait(t)); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if len(f.host.slots) == want {
			return
		}
	}
	t.Fatalf("%s: %d of %d places held", what, len(f.host.slots), cap(f.host.slots))
}

// callAll makes n undated calls at once and waits for every answer.
func callAll(t *testing.T, f *applicationV3GatewayFixture, n, first int) {
	t.Helper()
	call := personCall
	call.Instance = f.instance
	done := make(chan callReceived, n)
	for i := range n {
		go func() {
			r, err := f.undated(t.Context()).Call(receiptKey(first+i, time.Now()), call)
			done <- callReceived{r, err}
		}()
	}
	for range n {
		if got := waitCall(t, done); got.err != nil {
			t.Fatalf("a call after the places were freed failed: %v", got.err)
		}
	}
}

// Undated calls of a command that never answers hold every place of the
// host; when their caller closes, every place is free again and as many new
// calls all get in.
func TestApplicationV3UndatedCallsGiveTheirPlacesBackWhenTheirCallerLeaves(t *testing.T) {
	f := newApplicationV3GatewayFixture(t)
	_, release := holdCommand(f)
	leave, stop := context.WithCancel(t.Context())
	places, done := fillPlaces(t, f, leave, 800)
	stop()
	for range places {
		waitCall(t, done)
	}
	waitPlaces(t, f, 0, "places stayed held after their caller left")
	close(release)
	f.mu.Lock()
	f.answer = nil
	f.mu.Unlock()
	callAll(t, f, places, 900)
	waitPlaces(t, f, 0, "the new calls kept places after they answered")
}

// The same when the application's host goes away while the calls wait.
func TestApplicationV3UndatedCallsGiveTheirPlacesBackWhenTheHostGoes(t *testing.T) {
	f := newApplicationV3GatewayFixture(t)
	_, release := holdCommand(f)
	defer close(release)
	places, done := fillPlaces(t, f, t.Context(), 1000)
	f.server.Close()
	for range places {
		waitCall(t, done)
	}
	waitPlaces(t, f, 0, "places stayed held after the application's host went")
	callAll(t, f, places, 1100)
	waitPlaces(t, f, 0, "the new calls kept places after they answered")
}
