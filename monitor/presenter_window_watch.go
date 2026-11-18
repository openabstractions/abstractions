package main

import (
	"log/slog"
	"sync"
	"time"
)

// Window steps a leased question passes before the person sees it.
const (
	// windowStepHanded: the question waits for the window thread to take it.
	windowStepHanded = "handed to the window thread"
	// windowStepShowing: the window thread took it and has not shown it yet.
	windowStepShowing = "taken by the window thread, not shown"
)

// windowHandoff watches one leased question from its handoff to the window
// thread until that thread confirms it: shown, or returned as answered,
// withdrawn, expired or held back by a locked session or another desktop.
// A question still unconfirmed when its unrenewed presentation lease has
// ended and one more presenter call budget (trayCallBudget) has passed calls
// stalled with the step it stood at. The lease renews only after the
// question is shown. One timer runs per handed question and none while no
// question is handed. A shown question needs no confirmation, however long
// it stands unanswered.
type windowHandoff struct {
	mu    sync.Mutex
	timer *time.Timer
	step  string
}

// watchWindowHandoff starts the watch of question id, whose presentation
// lease ends at expires. A nil stalled watches nothing.
func watchWindowHandoff(stalled func(step string), id string, expires time.Time) *windowHandoff {
	w := &windowHandoff{step: windowStepHanded}
	if stalled == nil {
		return w
	}
	w.timer = time.AfterFunc(time.Until(expires)+trayCallBudget, func() {
		w.mu.Lock()
		step, live := w.step, w.timer != nil
		w.timer = nil
		w.mu.Unlock()
		if live {
			slog.Warn("question {id} was not confirmed by the window thread; it stood at {step} when its time to confirm ended; the presenter ends itself", "component", "question window", "id", id, "step", step)
			stalled(step)
		}
	})
	return w
}

// taken records that the window thread took the question.
func (w *windowHandoff) taken() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.step = windowStepShowing
}

// confirmed ends the watch: the window thread showed the question or
// returned it.
func (w *windowHandoff) confirmed() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.timer != nil {
		w.timer.Stop()
		w.timer = nil
	}
}

// presenterStalledExit is the exit code of a presenter that ended itself
// because its window thread stopped confirming questions. The runtime's
// supervisor starts a new presenter at its next check.
const presenterStalledExit = 3

// endStalledPresenter is the presenter's stalled: it ends the process
// through exit with presenterStalledExit.
func endStalledPresenter(exit func(int)) func(string) {
	return func(string) { exit(presenterStalledExit) }
}
