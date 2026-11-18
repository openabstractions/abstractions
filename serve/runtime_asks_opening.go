package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	"github.com/openabstractions/abstraction-identity/listen"
	rights "github.com/openabstractions/abstraction-rights/go"
)

// bookOpening follows the asks Book's comparison with the configured rights
// state at this start (asks.Book.OpenAfterRights). Until it succeeds the
// Book takes no question and applies no answer.
type bookOpening struct {
	mu sync.Mutex
	// withdrawn holds the questions the opening withdrew until
	// withdrawStale reports them.
	withdrawn []asks.Record
	// served is set once withdrawStale ran: an opening after it reports
	// its withdrawn questions itself.
	served bool
	// ended is closed when the opening ends: the Book opened, or it stays
	// closed for this run.
	ended chan struct{}
	// marks is the applications directory each try reads the registry
	// marks from.
	marks *applicationDirectory
	// stop ends the opening that goes on after the start's time; done is
	// closed when it has ended.
	stop context.CancelFunc
	done chan struct{}
	// closed is the cause the Book takes no question yet, or nil.
	closed atomic.Pointer[error]
}

// endedSignal is closed when the opening ends.
func (o *bookOpening) endedSignal() chan struct{} {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.ended == nil {
		o.ended = make(chan struct{})
	}
	return o.ended
}

// end marks the opening ended, with the Book open when closed is nil.
func (o *bookOpening) end() {
	ended := o.endedSignal()
	select {
	case <-ended:
	default:
		close(ended)
	}
}

// The pauses between the tries within the start's time double from the
// first to the most.
const (
	openRetryFirst = 10 * time.Millisecond
	openRetryMost  = 200 * time.Millisecond
)

// After the start's time the pauses between tries double from openLaterFirst
// to openLaterMost, until the Book opens or the runtime ends.
const (
	openLaterFirst = 2 * openRetryMost
	openLaterMost  = time.Minute
)

// bookClosedNotice is how long the Book stays closed before the log names
// the cause.
const bookClosedNotice = time.Minute

// errNotYetCompared is the cause the Book takes no question before its
// opening ends.
var errNotYetCompared = errors.New("asks: the Book is not yet compared with the rights state")

// openAfterRights lets the Book decide once it is compared with the
// configured rights state (asks.Book.OpenAfterRights). Each epoch read
// takes the opening's own time, and a step that fails is tried again until
// that time ends: a slow read at a cold logon or a file held for a moment
// opens the Book within the start. When the time ends the start goes on and
// the opening goes on in the background, with pauses that grow up to
// openLaterMost, until the Book opens or the runtime ends; stopOpening ends
// it. A rights state that is off for this run, or that has no epoch, and a
// Book file no read can open are tried once: the Book stays closed for this
// run and the cause is reported.
func (a *runtimeAsks) openAfterRights(ctx context.Context, policy *rights.DecisionPolicy, outage bool) {
	if a == nil || a.book == nil || policy == nil {
		return
	}
	o := &a.opening
	since := time.Now()
	withdrawn, err, final := a.tryOpen(ctx, policy, outage)
	if err == nil {
		o.mu.Lock()
		o.withdrawn = withdrawn
		o.mu.Unlock()
		o.closed.Store(nil)
		o.end()
		return
	}
	o.closed.Store(&err)
	if final || ctx.Err() != nil {
		o.end()
		if a.report != nil {
			a.report(fmt.Errorf("asks: the Book takes no question and applies no answer at this start: %w", err))
		}
		return
	}
	later, stop := context.WithCancel(ctx)
	o.stop, o.done = stop, make(chan struct{})
	go func() {
		defer close(o.done)
		a.openLater(later, policy, since)
	}()
}

// tryOpen compares the Book with the rights state within the opening's
// own time, trying a failed step again after a pause. final reports a
// failure no later try changes (openOnce).
func (a *runtimeAsks) tryOpen(ctx context.Context, policy *rights.DecisionPolicy, outage bool) (withdrawn []asks.Record, err error, final bool) {
	open, cancel := context.WithTimeout(ctx, listen.IOIdle())
	defer cancel()
	pause := openRetryFirst
	for {
		withdrawn, err, final := a.openOnce(open, policy, outage)
		if err == nil || final || open.Err() != nil {
			return withdrawn, err, final
		}
		if pauseOpening(open, pause) != nil {
			return nil, err, false
		}
		pause = min(2*pause, openRetryMost)
	}
}

// openOnce compares the Book with the rights state once within ctx. final
// reports a rights state that is off for this run or has no epoch, and a
// Book file no read can open (asks.ErrBookRefused).
func (a *runtimeAsks) openOnce(ctx context.Context, policy *rights.DecisionPolicy, outage bool) (withdrawn []asks.Record, err error, final bool) {
	// A rights state that has no epoch is known at the first read.
	noEpoch := false
	epoch := func() (string, error) {
		read, err := decisionEpoch(ctx, policy)
		noEpoch = err == nil && read == ""
		return read, err
	}
	receipted := func(id string) (bool, error) { return answerReceipted(policy, id) }
	withdrawn, err = a.book.OpenAfterRights(ctx, epoch, receipted)
	if err == nil {
		return withdrawn, nil, false
	}
	return nil, err, outage || noEpoch || errors.Is(err, asks.ErrBookRefused)
}

// pauseOpening waits d, or until ctx ends.
func pauseOpening(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// openLater tries the opening again after growing pauses until the Book
// opens or ctx ends. The registry marks are read again before each try.
// One log line names the cause once the Book has stayed closed for
// bookClosedNotice.
func (a *runtimeAsks) openLater(ctx context.Context, policy *rights.DecisionPolicy, since time.Time) {
	o := &a.opening
	defer o.end()
	noticed := false
	for pause := openLaterFirst; ; pause = min(2*pause, openLaterMost) {
		if pauseOpening(ctx, pause) != nil {
			return
		}
		a.readRetryMarks(ctx, o.marks)
		// One try a round, within the opening's own time; the pauses
		// between rounds are the retry.
		try, cancel := context.WithTimeout(ctx, listen.IOIdle())
		withdrawn, err, final := a.openOnce(try, policy, false)
		cancel()
		if err == nil {
			a.openedLate(withdrawn, since, noticed)
			return
		}
		if ctx.Err() != nil {
			return
		}
		o.closed.Store(&err)
		if final {
			if a.report != nil {
				a.report(fmt.Errorf("asks: the Book takes no question and applies no answer at this start: %w", err))
			}
			return
		}
		if !noticed && time.Since(since) >= bookClosedNotice {
			noticed = true
			slog.Warn("asks: questions wait: the permission list could not be compared with the permissions for {duration}; OpenAbstractions keeps trying",
				"duration", time.Since(since).Round(time.Second).String(), "cause", err.Error())
		}
	}
}

// openedLate runs the start's steps after an opening that ended after the
// start's time. The Book itself withdrew the questions bound to the previous
// runtime, retired the answers without receipts and took the marked answers
// before it took any question. When withdrawStale ran already, the withdrawn
// questions are reported and the listed full-tools removals are tried here,
// as withdrawStale does; then the requests that wait are let go and the
// pending typed requests are settled again.
func (a *runtimeAsks) openedLate(withdrawn []asks.Record, since time.Time, noticed bool) {
	o := &a.opening
	o.mu.Lock()
	served := o.served
	if !served {
		o.withdrawn = withdrawn
	}
	o.mu.Unlock()
	if served {
		a.reportWithdrawn(withdrawn)
		a.rights.retryFullToolsRemovals()
	}
	o.closed.Store(nil)
	o.end()
	a.book.Gate().Advance()
	a.settleSoon()
	if noticed {
		slog.Info("asks: questions are asked again: the permission list opened after {duration}", "duration", time.Since(since).Round(time.Second).String())
	}
}

// stopOpening ends an opening that goes on after the start's time and waits
// for it. It may be called more than once.
func (a *runtimeAsks) stopOpening() {
	if a == nil || a.opening.stop == nil {
		return
	}
	a.opening.stop()
	<-a.opening.done
}

// awaitBook waits until ctx's deadline for an opening that goes on to end
// and returns the cause the Book takes no question, or nil once it takes
// them. A caller without a deadline reads the cause at once.
func (a *runtimeAsks) awaitBook(ctx context.Context) error {
	if _, ok := ctx.Deadline(); !ok {
		return a.awaitOpening(nil)
	}
	return a.awaitOpening(ctx.Done())
}

// awaitOpening waits for an opening that goes on to end, or until stop
// closes, and returns the cause the Book takes no question, or nil. A nil
// stop reads the cause at once.
func (a *runtimeAsks) awaitOpening(stop <-chan struct{}) error {
	if a == nil {
		return nil
	}
	o := &a.opening
	if o.closed.Load() == nil {
		return nil
	}
	if stop != nil {
		select {
		case <-o.endedSignal():
		case <-stop:
		}
	}
	if cause := o.closed.Load(); cause != nil {
		return *cause
	}
	return nil
}

// whenOpen runs step now when the Book takes questions, or in the background
// once an opening that goes on ends with the Book open. The returned stop
// ends the wait and waits for a step that runs.
func (a *runtimeAsks) whenOpen(ctx context.Context, step func()) (stop func()) {
	if a == nil || a.opening.closed.Load() == nil {
		step()
		return func() {}
	}
	wait, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if a.awaitOpening(wait.Done()) == nil {
			step()
		}
	}()
	return func() { cancel(); <-done }
}

var errNoRegistryMarks = errors.New("asks: this runtime has no applications directory")

// bindRetryMarks gives the Book the question ids the registry marks of d
// name, read now, before the Book's opening takes its lock. A try after the
// start's time reads them again from the same directory.
func (a *runtimeAsks) bindRetryMarks(ctx context.Context, d *applicationDirectory) {
	if a == nil || a.book == nil {
		return
	}
	a.opening.marks = d
	a.readRetryMarks(ctx, d)
}

// readRetryMarks gives the Book the registry marks of d as they read now.
func (a *runtimeAsks) readRetryMarks(ctx context.Context, d *applicationDirectory) {
	if d == nil {
		// Without the registry no mark can be read: the retry waits for a
		// start that has one.
		a.book.SetRetryMarks(func(string) (bool, error) { return false, errNoRegistryMarks })
		return
	}
	named, err := d.markQuestions(ctx)
	a.book.SetRetryMarks(func(id string) (bool, error) { return named[id], err })
}

// decisionEpoch reads the rights epoch for the opening; a test slows or
// fails it.
var decisionEpoch = func(ctx context.Context, policy *rights.DecisionPolicy) (string, error) {
	return policy.DecisionEpochContext(ctx)
}

// withdrawStale withdraws every pending question bound to the previous
// runtime's memory (asks ASK-S1): a system-access question's ticket died with
// that runtime, so it must never be answered after this start. The runtime
// calls it only once it owns its endpoints (host.Listen succeeded) and before
// it serves any request, so a second runtime that cannot bind the endpoints
// leaves the live runtime's questions alone. A Book that opens later
// withdraws them in its opening, and openedLate reports them.
func (a *runtimeAsks) withdrawStale() error {
	if a == nil || a.book == nil {
		return nil
	}
	o := &a.opening
	o.mu.Lock()
	o.served = true
	opened := o.withdrawn
	o.withdrawn = nil
	o.mu.Unlock()
	withdrawn, err := a.book.WithdrawRuntimeBound()
	if err != nil {
		return fmt.Errorf("asks: withdraw the questions the previous runtime left pending: %w", err)
	}
	a.reportWithdrawn(append(opened, withdrawn...))
	a.rights.retryFullToolsRemovals()
	return nil
}

func (a *runtimeAsks) reportWithdrawn(withdrawn []asks.Record) {
	if len(withdrawn) > 0 && a.report != nil {
		a.report(fmt.Errorf("asks: withdrew %d question(s) left pending by the previous runtime", len(withdrawn)))
	}
}
