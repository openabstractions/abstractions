package main

import (
	asksapi "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"

	"context"
	"log/slog"
	"slices"
	"sync"
	"time"

	askclient "github.com/openabstractions/abstraction-asks/go/client"
)

// The presenter follows the asks Book through operator Observe (ASK-O18) and
// the person's session through its lock, unlock and desktop-switch events.

// sessionSignal is a session's change event. Every lock, unlock and input
// desktop switch closes the channel Changed returned before it.
type sessionSignal struct {
	mu sync.Mutex
	ch chan struct{}
}

// Changed returns the channel the next session change closes. Read it before
// checking the session, then wait on it.
func (s *sessionSignal) Changed() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ch == nil {
		s.ch = make(chan struct{})
	}
	return s.ch
}

func (s *sessionSignal) notify() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ch != nil {
		close(s.ch)
	}
	s.ch = make(chan struct{})
}

// sessionChanges is a presenter session that reports its changes.
type sessionChanges interface {
	Changed() <-chan struct{}
}

// sessionChanged is the session's next change, or nil (never) for a session
// that reports none.
func sessionChanged(session presenterSession) <-chan struct{} {
	if changes, ok := session.(sessionChanges); ok {
		return changes.Changed()
	}
	return nil
}

// untilSessionChange is ctx ended also by the session change changed.
func untilSessionChange(ctx context.Context, changed <-chan struct{}) (context.Context, context.CancelFunc) {
	return untilChangeOrWake(ctx, changed, nil)
}

// untilChangeOrWake is one observe attempt: ctx ended also by the session
// change changed, by a signal on woken, or after observeAttempt. A nil
// channel never ends it. The generated clients fill no limit of their own:
// a runtime that took the observe and never answers ends the attempt with
// context.DeadlineExceeded, a change or wake with context.Canceled, and the
// loop observes again either way.
func untilChangeOrWake(ctx context.Context, changed, woken <-chan struct{}) (context.Context, context.CancelFunc) {
	wait, cancel := context.WithTimeout(ctx, observeAttempt)
	if changed != nil || woken != nil {
		go func() {
			select {
			case <-changed:
				cancel()
			case <-woken:
				cancel()
			case <-wait.Done():
			}
		}()
	}
	return wait, cancel
}

// questionRequeue holds the questions whose answer ended unsent after their
// window closed, for the presenter loop to show again. add is safe from any
// goroutine; the loop takes the ids and wakes on Woken.
type questionRequeue struct {
	mu    sync.Mutex
	ids   []string
	woken chan struct{}
}

func newQuestionRequeue() *questionRequeue {
	return &questionRequeue{woken: make(chan struct{}, 1)}
}

// add queues id and wakes the loop.
func (q *questionRequeue) add(id string) {
	if q == nil || id == "" {
		return
	}
	q.mu.Lock()
	if !slices.Contains(q.ids, id) {
		q.ids = append(q.ids, id)
	}
	q.mu.Unlock()
	select {
	case q.woken <- struct{}{}:
	default:
	}
}

// take returns the queued ids and empties the queue.
func (q *questionRequeue) take() []string {
	if q == nil {
		return nil
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	ids := q.ids
	q.ids = nil
	return ids
}

// Woken signals once after one or more adds; nil for a nil queue.
func (q *questionRequeue) Woken() <-chan struct{} {
	if q == nil {
		return nil
	}
	return q.woken
}

// observeLimit is the longest wait one observe call may hold (asks@1 bounds
// wait_ms to 0..30000).
const observeLimit = 30 * time.Second

// observeAttempt bounds one observe call: the wait it declares, at most
// observeLimit, plus trayCallBudget, the time one presenter call takes to
// come back. Tests shorten it.
var observeAttempt = observeLimit + trayCallBudget

// observeWaitMS is how long one observe call waits: the call's bound, or
// what remains of ctx. A wait that ends with ctx leaves the caller its
// deadline error.
func observeWaitMS(ctx context.Context) int64 {
	wait := observeLimit
	if deadline, ok := ctx.Deadline(); ok {
		wait = min(wait, time.Until(deadline))
	}
	return max(wait.Milliseconds(), 0)
}

// runtimeRetry is how long a presenter waits before it reaches an
// unavailable runtime again. The runtime offers no ready event yet: the
// presenter's subscription to runtime ready belongs to READINESS-BY-EVENT.
// A session change ends the wait sooner.
const runtimeRetry = 3 * time.Second

func waitForRuntime(ctx context.Context, changed <-chan struct{}) error {
	timer := time.NewTimer(runtimeRetry)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
	case <-changed:
	}
	return nil
}

// runtimeRetryLimit is the longest wait between two tries of an answer that
// waits for the runtime: each wait doubles from runtimeRetry up to it, so an
// answer that waits long costs almost no CPU.
const runtimeRetryLimit = time.Minute

// runtimeBackoff is the growing wait between tries: runtimeRetry first,
// doubled after each try up to runtimeRetryLimit.
type runtimeBackoff struct{ next time.Duration }

// wait waits the present delay, or until ctx ends or changed signals, and
// doubles the next one. A session change ends the wait at once and starts
// the next one over at runtimeRetry.
func (b *runtimeBackoff) wait(ctx context.Context, changed <-chan struct{}) error {
	delay := b.next
	if delay <= 0 {
		delay = runtimeRetry
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		b.next = min(2*delay, runtimeRetryLimit)
	case <-changed:
		b.next = runtimeRetry
	}
	return nil
}

// questionObserver is operator@1's change feed (ASK-O18).
type questionObserver interface {
	ObserveContext(ctx context.Context, cursor string, waitMS int64) (asksapi.OccurrenceChangePage, error)
}

// errObserveRefused is an observation the runtime refused, such as an
// unavailable Book or a forbidden operator.
type errObserveRefused struct{ outcome askclient.OperatorPageOutcome }

func (e errObserveRefused) Error() string { return "asks observation refused: " + e.outcome.String() }

// occurrenceFeed follows the change feed for one shown occurrence. Its
// cursor is read before the occurrence is read, so a change committed between
// that read and the wait is still returned.
type occurrenceFeed struct {
	observer questionObserver
	cursor   string
	// changed is the session change the next wait follows. next takes it
	// before returning true, ahead of the caller's session check, so a change
	// landing after that check still ends the next wait.
	changed <-chan struct{}
}

// startOccurrenceFeed reads the feed's present position through observer.
// ok is false when the runtime offers no feed; the popup then closes on the
// person's action and on the session's own events only.
func startOccurrenceFeed(ctx context.Context, observer questionObserver, budget time.Duration) (occurrenceFeed, bool) {
	if observer == nil {
		return occurrenceFeed{}, false
	}
	read, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	present, err := observer.ObserveContext(read, "", 0)
	if err == nil && present.Outcome != askclient.OperatorPageOutcomePage {
		err = errObserveRefused{present.Outcome}
	}
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("question changes unavailable; the open question closes on its answer here: {cause}", "component", "panel", "cause", err)
		}
		return occurrenceFeed{}, false
	}
	return occurrenceFeed{observer: observer, cursor: present.Next}, true
}

// next waits until a change to id commits or the session changes, and
// returns true. It returns false when ctx ends or the feed ends. An
// unavailable runtime is waited for; a gap restarts the feed and returns
// true, so the caller re-reads the occurrence.
func (f *occurrenceFeed) next(ctx context.Context, id string, session presenterSession) bool {
	changed := f.changed
	if changed == nil {
		changed = sessionChanged(session)
	}
	moved := func() bool {
		f.changed = sessionChanged(session)
		return true
	}
	for {
		wait, cancel := untilSessionChange(ctx, changed)
		changes, err := f.observer.ObserveContext(wait, f.cursor, observeWaitMS(wait))
		sessionMoved := wait.Err() != nil
		cancel()
		switch {
		case ctx.Err() != nil:
			return false
		case sessionMoved:
			return moved()
		case ordinaryUnsupported(err):
			return false
		case err != nil || changes.Outcome == askclient.OperatorPageOutcomeUnavailable:
			if waitForRuntime(ctx, changed) != nil {
				return false
			}
			continue
		case changes.Outcome == askclient.OperatorPageOutcomeGap:
			f.cursor = ""
			restart, ok := startOccurrenceFeed(ctx, f.observer, observeLimit)
			if !ok {
				return false
			}
			*f = restart
			return moved()
		case changes.Outcome != askclient.OperatorPageOutcomePage:
			return false
		}
		f.cursor = changes.Next
		for _, change := range changes.Changes {
			if change.ID == id {
				return moved()
			}
		}
	}
}

// observerOf is the operator's change feed, or nil when it offers none.
func observerOf(operator any) questionObserver {
	observer, _ := operator.(questionObserver)
	return observer
}
