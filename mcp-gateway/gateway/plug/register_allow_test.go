package plug

import (
	"context"
	"sync"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
)

// pendingRuntime refuses registration as name_pending until answer closes,
// then answers with reason: "" registers, any other word refuses with it.
// A parked ObserveOwn wakes once with a moved cursor when the answer comes,
// as the runtime moves it once per answer, and otherwise waits for ctx.
type pendingRuntime struct {
	ctx    context.Context
	answer chan struct{}
	reason string
	parks  chan int

	mu        sync.Mutex
	registers int
	parked    int
	woke      bool
}

func (r *pendingRuntime) answered() bool {
	select {
	case <-r.answer:
		return true
	default:
		return false
	}
}

func (r *pendingRuntime) Register(applications.RegisterRequest) (applications.Change, error) {
	r.mu.Lock()
	r.registers++
	r.mu.Unlock()
	switch {
	case !r.answered():
		return applications.Change{Outcome: applications.OutcomeForbidden, Reason: namePending}, nil
	case r.reason == "":
		return applications.Change{Outcome: applications.OutcomeConflict}, nil
	}
	return applications.Change{Outcome: applications.OutcomeForbidden, Reason: r.reason}, nil
}

func (r *pendingRuntime) ObserveOwn(string, int64) (applications.OwnRegistrationPage, error) {
	cursor := "before"
	if r.answered() {
		cursor = "after"
	}
	return applications.OwnRegistrationPage{Outcome: applications.OutcomePage, Cursor: cursor, Registrations: []applications.OwnRegistration{}}, nil
}

func (r *pendingRuntime) ObserveOwnWithPrevious(applications.OwnRegistrationPage) (applications.OwnRegistrationPage, error) {
	r.mu.Lock()
	r.parked++
	parked := r.parked
	r.mu.Unlock()
	if r.parks != nil {
		r.parks <- parked
	}
	select {
	case <-r.answer:
		r.mu.Lock()
		wake := !r.woke
		r.woke = true
		r.mu.Unlock()
		if wake {
			return applications.OwnRegistrationPage{Outcome: applications.OutcomeStale}, nil
		}
	case <-r.ctx.Done():
		return applications.OwnRegistrationPage{}, r.ctx.Err()
	}
	<-r.ctx.Done()
	return applications.OwnRegistrationPage{}, r.ctx.Err()
}

func runPending(t *testing.T, reason string) (*pendingRuntime, error) {
	t.Helper()
	ctx := t.Context()
	runtime := &pendingRuntime{ctx: ctx, answer: make(chan struct{}), reason: reason}
	done := make(chan error, 1)
	go func() { done <- registerWith(ctx, runtime, "example.exe") }()
	close(runtime.answer)
	select {
	case err := <-done:
		return runtime, err
	case <-ctx.Done():
		t.Fatal("the plug's wait did not end after the answer")
	}
	return nil, nil
}

// A plug whose name is pending at its first registration parks on its own
// registration and finishes when the person allows.
func TestPlugRegistersAfterTheNameIsAllowed(t *testing.T) {
	runtime, err := runPending(t, "")
	if err != nil {
		t.Fatal(err)
	}
	if runtime.registers > 2 || runtime.parked > 1 {
		t.Fatalf("registers %d, parked waits %d", runtime.registers, runtime.parked)
	}
}

// A Deny wakes the parked wait; the plug registers once more and stops on
// the refusal.
func TestPlugStopsWaitingAfterTheNameIsDenied(t *testing.T) {
	runtime, err := runPending(t, "name")
	if err == nil {
		t.Fatal("a denied name registered")
	}
	if runtime.registers > 2 || runtime.parked > 1 {
		t.Fatalf("registers %d, parked waits %d", runtime.registers, runtime.parked)
	}
}

// A registration that meets name_pending again after a Deny parks again:
// the plug neither loops on Register nor wakes on its own.
func TestPlugParksAgainWhenTheNameIsPendingAfterADeny(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	runtime := &pendingRuntime{ctx: ctx, answer: make(chan struct{}), reason: namePending, parks: make(chan int, 4)}
	done := make(chan error, 1)
	go func() { done <- registerWith(ctx, runtime, "example.exe") }()
	<-runtime.parks
	close(runtime.answer)
	select {
	case n := <-runtime.parks:
		if n != 2 {
			t.Fatalf("parked waits %d", n)
		}
	case <-t.Context().Done():
		t.Fatal("the plug did not park again")
	}
	cancel()
	<-done
	if runtime.registers != 2 || runtime.parked != 2 {
		t.Fatalf("registers %d, parked waits %d", runtime.registers, runtime.parked)
	}
}

// windowRuntime lands the person's answer inside the first Register: the
// call refuses name_pending, and by its return the answer has moved the
// own-registration cursor. A wait on the moved cursor never wakes.
type windowRuntime struct {
	ctx       context.Context
	mu        sync.Mutex
	answered  bool
	registers int
}

func (r *windowRuntime) cursor() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.answered {
		return "after"
	}
	return "before"
}

func (r *windowRuntime) Register(applications.RegisterRequest) (applications.Change, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.registers++
	if r.answered {
		return applications.Change{Outcome: applications.OutcomeConflict}, nil
	}
	r.answered = true
	return applications.Change{Outcome: applications.OutcomeForbidden, Reason: namePending}, nil
}

func (r *windowRuntime) ObserveOwn(string, int64) (applications.OwnRegistrationPage, error) {
	return applications.OwnRegistrationPage{Outcome: applications.OutcomePage, Cursor: r.cursor(), Registrations: []applications.OwnRegistration{}}, nil
}

func (r *windowRuntime) ObserveOwnWithPrevious(previous applications.OwnRegistrationPage) (applications.OwnRegistrationPage, error) {
	if c := r.cursor(); c != previous.Cursor {
		return applications.OwnRegistrationPage{Outcome: applications.OutcomePage, Cursor: c, Registrations: []applications.OwnRegistration{}}, nil
	}
	<-r.ctx.Done()
	return applications.OwnRegistrationPage{}, r.ctx.Err()
}

// An answer that lands between the Register and the wait wakes the plug:
// it waits on the page read before the Register and registers again.
func TestPlugRegistersWhenTheAnswerLandsBeforeItWaits(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	runtime := &windowRuntime{ctx: ctx}
	done := make(chan error, 1)
	go func() { done <- registerWith(ctx, runtime, "example.exe") }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-t.Context().Done():
		t.Fatal("the plug waited on the state after the answer")
	}
	if runtime.registers != 2 {
		t.Fatalf("registers %d", runtime.registers)
	}
}
