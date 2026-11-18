//go:build windows && !panel

package main

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/probe"
	identity "github.com/openabstractions/abstraction-identity"
)

// heldWindowSurface is a window thread that stands still: a handed question
// is never taken until release closes. shown makes it show the question and
// then wait for release unanswered.
type heldWindowSurface struct {
	fakeSurface
	show    bool
	handed  chan time.Time
	release chan struct{}
}

func (s *heldWindowSurface) AskLeased(_ context.Context, occurrence bookOccurrence, start func() bool, shown func()) (string, error) {
	s.handed <- time.Now()
	if s.show {
		if !start() {
			return "", errPromptNotShown
		}
		shown()
	}
	<-s.release
	return "", errPromptNotShown
}

// A presenter whose window thread stops taking questions ends itself with
// presenterStalledExit, naming the step; the next presenter shows the same
// pending question. A question that is shown and stays unanswered for longer
// than that bound keeps its presenter.
func TestAStalledQuestionWindowEndsItsPresenter(t *testing.T) {
	book, operator := trayTestBook(t, func(peer *identity.Peer) (string, bool) {
		process, err := peer.Process.AtLeast(identity.ProofKernel)
		return "fixture-desktop", err == nil && process.PID == os.Getpid()
	})
	resolve := func(context.Context) (presenterOperator, error) { return operator, nil }
	id := ask(t, book, "stalled-window", "app.exe", "abstraction.model/lookup", "hf")

	run := func(surface presenterSurface, stalled func(string)) (context.CancelFunc, chan struct{}) {
		ctx, cancel := context.WithCancel(t.Context())
		presenter := &questionPresenter{session: unlockedSession(), surface: surface, account: probe.Self().Account, operator: resolve, stalled: stalled}
		done := make(chan struct{})
		go func() {
			defer close(done)
			observeTrayLoop(ctx, presenter, func() { t.Error("the question opened the Panel") })
		}()
		return cancel, done
	}

	held := &heldWindowSurface{fakeSurface: fakeSurface{dismissed: make(chan struct{})}, handed: make(chan time.Time, 4), release: make(chan struct{})}
	type end struct {
		step string
		code int
		at   time.Time
	}
	ended := make(chan end, 1)
	var endFirst context.CancelFunc
	stalled := func(step string) {
		endStalledPresenter(func(code int) {
			ended <- end{step: step, code: code, at: time.Now()}
			endFirst()
		})(step)
	}
	endFirst, firstDone := run(held, stalled)
	var handedAt time.Time
	select {
	case handedAt = <-held.handed:
	case <-t.Context().Done():
		t.Fatal("the question never reached the window thread")
	}
	var got end
	select {
	case got = <-ended:
	case <-t.Context().Done():
		t.Fatal("the stalled presenter kept running")
	}
	if got.step != windowStepHanded || got.code != presenterStalledExit {
		t.Fatalf("the presenter ended at %q with %d", got.step, got.code)
	}
	bound := got.at.Sub(handedAt)
	close(held.release)
	<-firstDone

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	next := &startupSurface{fakeSurface: fakeSurface{dismissed: make(chan struct{})}, stop: cancel}
	presenter := &questionPresenter{session: unlockedSession(), surface: next, account: probe.Self().Account, operator: resolve, stalled: func(step string) { t.Errorf("the new presenter stalled at %q", step) }}
	observeTrayLoop(ctx, presenter, func() { t.Error("the question opened the Panel") })
	next.mu.Lock()
	ids := next.ids
	next.mu.Unlock()
	if len(ids) != 1 || ids[0] != id {
		t.Fatalf("the new presenter showed %v, want %s", ids, id)
	}

	ask(t, book, "shown-unanswered", "other.exe", "abstraction.model/lookup", "hf")
	shown := &heldWindowSurface{fakeSurface: fakeSurface{dismissed: make(chan struct{})}, show: true, handed: make(chan time.Time, 4), release: make(chan struct{})}
	stopShown, shownDone := run(shown, func(step string) { t.Errorf("a shown question ended its presenter at %q", step) })
	select {
	case <-shown.handed:
	case <-t.Context().Done():
		t.Fatal("the second question never reached the window thread")
	}
	wait := time.NewTimer(bound + bound/2)
	select {
	case <-wait.C:
	case <-t.Context().Done():
		t.Fatal("the test ended before the shown question outlasted the bound")
	}
	stopShown()
	close(shown.release)
	<-shownDone
}
