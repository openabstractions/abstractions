//go:build windows && !panel

package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"sync/atomic"
	"time"

	askclient "github.com/openabstractions/abstraction-asks/go/client"
	"github.com/openabstractions/abstraction-facade/go/probe"
	"github.com/openabstractions/abstractions/monitor/win"
)

// This file is the Asks presenter's drawing side. Only the presenter program
// ("OpenAbstractions Presenter.exe", built with -tags presenter) runs it; the
// shipped Panel is built with -tags panel and links none of it (ARCHITECTURE:
// native questions and notifications are drawn by the Asks presenter
// process).

// runPresenter is the account's native question and notification presenter:
// a client of the runtime's public asks operator service in the signed-in
// user's session. Its hidden window owns the message loop and session-lock
// notifications. The Panel is opened through its ordinary entry point only
// when needed.
func runPresenter() error {
	endpoint := ""
	if panelExplicit != nil {
		endpoint = panelExplicit.Endpoint
	}
	release, acquired, err := claimQuestionPresenter(endpoint)
	if err != nil {
		return err
	}
	if !acquired {
		return nil
	}
	defer release()
	lifetime, stop := context.WithCancel(context.Background())
	defer stop()
	var logSink panelLog
	// The claimed presenter reports the crash an earlier run left, then
	// keeps its own fatal output in its state folder (architect ruling
	// 2026-11-24 generated-only, ruling 5).
	if err := startPresenterCrashOutputIn(lifetime, endpoint, &logSink); err != nil {
		slog.Warn("presenter crash output unavailable failed", "component", "presenter crash output unavailable", "cause", err)
	}
	permissionFailures := make(chan map[string]string, 8)
	permissionLogDone := make(chan struct{})
	go func() {
		defer close(permissionLogDone)
		var sink panelLog
		sink.writePermissionCompletions(lifetime, permissionFailures)
	}()
	defer func() {
		stop()
		<-permissionLogDone
	}()
	if panelExplicit == nil {
		startSessionDuties(lifetime)
	}

	var startErr error
	stopNotifications := func() {}
	defer func() { stop(); stopNotifications() }()
	err = win.RunHidden(trayDisplayName, func(w *win.Window) {
		session := &trayWindowsSession{}
		if err := watchTraySession(w, session); err != nil {
			startErr = fmt.Errorf("native question prompts unavailable; open Questions in the Panel: %w", err)
			w.Close()
			return
		}
		session.prompting = true
		// Application notifications (ASK-N7) share this process and its
		// session; questions keep working when toasts cannot start.
		stopNotifications = startNotifications(lifetime, session)
		openQuestions := func() {
			// A failure here is no action the person took: it is logged and
			// shows no popup (architect popup ruling 2026-11-10, row 33).
			if err := launchQuestionPanel(); err != nil {
				slog.Warn("open Questions failed", "component", "open Questions", "cause", err)
			}
		}
		presenter := windowsPresenter(w, session)
		presenter.permissionFailures = permissionFailures
		presenter.stalled = endStalledPresenter(os.Exit)
		presenter.shown = func(ctx context.Context, attrs map[string]string) {
			if err := logSink.record(ctx, slog.LevelInfo, popupWindowMessage, attrs); err != nil {
				slog.Warn("question window record failed", "component", "question window record", "cause", err)
			}
		}
		go observeTrayLoop(lifetime, presenter, openQuestions)
	})
	if err != nil {
		return err
	}
	return startErr
}

// startPresenterCrashOutputIn runs startPresenterCrashOutput in the state
// folder of the presenter claimed for endpoint. A failed report is one WARN
// record through the presenter's own log.
func startPresenterCrashOutputIn(ctx context.Context, endpoint string, sink *panelLog) error {
	dir, err := presenterStateFolder(endpoint)
	if err != nil {
		return err
	}
	session, err := presenterSessionID()
	if err != nil {
		return err
	}
	return startPresenterCrashOutput(ctx, dir, presenterCrashOutputName(session), reportPresenterCrash, func(err error) {
		warnPresenterCrashNotReported(ctx, sink, err)
	})
}

// windowsPresenter is the presenter over the hidden window w: the native
// question surface, the asks operator, the spend reader and the provider
// credential form.
func windowsPresenter(w *win.Window, session *trayWindowsSession) *questionPresenter {
	return &questionPresenter{
		session:          session,
		surface:          &trayWindowsSurface{w: w, session: session},
		operator:         defaultPresenterOperator,
		spend:            presenterSpend,
		questionGrants:   questionGrantPages,
		providerForms:    nativeProviderForm,
		providerComplete: completeProviderConnection,
		account:          probe.Self().Account,
	}
}

// runPresentOnce is the presenter's -present mode: a Panel operation that
// needs the person's own consent hands it the one Book occurrence it raised
// (Setup's question, or Finish setup's credential form) by its id, and waits.
// The presenter reads everything it draws from the Book; an id that names no
// Book occurrence of those two kinds is refused without drawing. The exit
// code is the occurrence's outcome (occurrenceExitCode).
func runPresentOnce(id string) int {
	var result presentResult
	err := win.RunHidden(trayDisplayName, func(w *win.Window) {
		session := &trayWindowsSession{prompting: true}
		if err := watchTraySession(w, session); err != nil {
			result = presentResult{Outcome: presentFailed, Err: err}
			w.Close()
			return
		}
		presenter := windowsPresenter(w, session)
		go func() {
			result = withQuestionPopup(context.Background(), claimQuestionPopup, func(ctx context.Context) presentResult {
				return presenter.presentOccurrence(ctx, id)
			})
			// The window has closed; the process ends once the answer has.
			result = awaitAnswer(context.Background(), result)
			w.Do(w.Close)
		}()
	})
	if err != nil {
		result = presentResult{Outcome: presentFailed, Err: err}
	}
	if result.Err != nil {
		slog.Warn("present failed", "component", "present", "present", id, "cause", result.Err)
	}
	return occurrenceExitCode(occurrenceOutcome(result))
}

// trayWindowsSession is prompting only while WTS lock notifications are
// registered and the input desktop is the user's unlocked Default desktop.
// Its signal reports every lock, unlock and input-desktop switch.
type trayWindowsSession struct {
	sessionSignal
	prompting bool
	revision  atomic.Uint64
}

// watchTraySession closes the open question on a lock, advances the
// session's revision, and signals every lock, unlock and desktop switch. It
// fails closed when Windows cannot deliver lock changes. A desktop switch
// Windows cannot report is logged; presentation then resumes on the next
// lock, unlock or question change.
func watchTraySession(w *win.Window, session *trayWindowsSession) error {
	if err := w.WatchSessionChanges(func(locked bool) {
		if locked {
			session.revision.Add(1)
			win.DismissActiveQuestion()
		}
		session.notify()
	}); err != nil {
		return err
	}
	if err := w.WatchDesktopSwitch(session.notify); err != nil {
		slog.Warn("native question prompts failed", "component", "native question prompts", "cause", err)
	}
	return nil
}

func (s *trayWindowsSession) Revision() uint64 { return s.revision.Load() }

func (s *trayWindowsSession) Unlocked() bool { return s.prompting && win.InteractiveDesktop() }

// trayWindowsSurface shows the native dialog on the hidden window's thread. showing
// is touched only on that thread, so a Dismiss queued after one prompt closed
// cannot close the next one.
type trayWindowsSurface struct {
	w       *win.Window
	session *trayWindowsSession
	showing bool
}

// trayWindowsQuestionPrompt maps the existing private display view only.
// It performs no question read, answer or permission change.
func trayWindowsQuestionPrompt(prompt trayQuestionPresentation) (win.QuestionPrompt, error) {
	selection, err := selectNativeQuestionPresentation(prompt)
	if err != nil {
		return win.QuestionPrompt{}, err
	}
	choices := make([]win.QuestionChoice, 0, len(prompt.Choices))
	for _, choice := range prompt.Choices {
		choices = append(choices, win.QuestionChoice{Label: trayDialogText(choice.Label), Value: choice.Option})
	}
	if permission := selection.card; permission != nil {
		prompt.Instruction = permission.Instruction
		prompt.Content = permission.Content
		prompt.Details = permission.Details
		prompt.Footer = permission.Footer
	}
	native := win.QuestionPrompt{
		Title:         trayDialogText(prompt.Title),
		Instruction:   trayDialogText(prompt.Instruction),
		Content:       trayDialogText(prompt.Content),
		Details:       trayDialogText(prompt.Details),
		Footer:        trayDialogText(prompt.Footer),
		Choices:       choices,
		Default:       prompt.Default,
		Dismiss:       prompt.Dismiss,
		AppChoice:     selection.choice,
		Permission:    selection.consent,
		PairingPrompt: selection.pairing,
		Level:         win.PromptLevel(prompt.Level),
	}
	if permission := selection.card; permission != nil {
		var warning *string
		if permission.Warning != nil {
			text := trayDialogText(*permission.Warning)
			warning = &text
		}
		native.PermissionView = &win.PermissionView{
			Question: trayDialogText(permission.Question), Requester: trayDialogText(permission.Requester),
			Publisher: trayDialogText(permission.Publisher), Scope: trayDialogText(permission.Scope),
			Effects:          trayDialogText(permission.Effects),
			RequesterProgram: permission.RequesterProgram,
			Warning:          warning,
		}
	}
	if form := prompt.CredentialForm; form != nil {
		native.CredentialForm = &win.CredentialForm{Label: form.Label, BudgetUnit: form.BudgetUnit, NeedsKey: form.NeedsKey, DefaultBudget: form.DefaultBudget, PendingReason: form.PendingReason,
			NeedsKeyNow: form.NeedsKeyNow, RetryOnly: form.RetryOnly,
			Warning: form.Warning, GetKey: func() { openExternal(form.KeyPage) }, Allow: func(ctx context.Context, candidate []byte, budget int64) error {
				return form.Allow(ctx, candidate, budget)
			}}
	}
	return native, nil
}

func (*trayWindowsSurface) CredentialFormSupported() bool { return win.CredentialFormSupported() }

func (s *trayWindowsSurface) Ask(occurrence bookOccurrence) (string, error) {
	return s.AskLeased(context.Background(), occurrence, func() bool { return true }, func() {})
}

func (s *trayWindowsSurface) AskLeased(ctx context.Context, occurrence bookOccurrence, start func() bool, started func()) (string, error) {
	native, err := trayWindowsQuestionPrompt(occurrence.Presentation())
	if err != nil {
		return "", err
	}
	if kind := occurrence.Authority(); kind != "" {
		native.RealInputOnly, native.Kind = true, kind
	}
	if commit := occurrence.Commit(); commit != nil {
		native.Commit = commit.begin
	}
	answered := occurrence.Answered()
	if answered != nil {
		views := make(chan win.AnsweredPrompt, 1)
		closed := make(chan struct{})
		defer close(closed)
		go func() {
			select {
			case v := <-answered.Views():
				views <- win.AnsweredPrompt{Heading: trayDialogText(v.Heading), Body: trayDialogText(v.Body), Details: trayDialogText(v.Details), Undo: v.Undo && v.UndoRun != nil, UndoCommit: v.UndoRun}
			case <-closed:
			}
		}()
		native.Answered, native.AnsweredHold = views, askAnsweredHold
	}
	type reply struct {
		option string
		err    error
	}
	done := make(chan reply, 1)
	s.w.Do(func() {
		// A lock, the secure desktop or a screen saver between queueing and
		// running leaves the prompt unshown; the question is deferred.
		if ctx.Err() != nil || !s.session.Unlocked() {
			done <- reply{err: errPromptNotShown}
			return
		}
		if !start() || ctx.Err() != nil || !s.session.Unlocked() {
			done <- reply{err: errPromptNotShown}
			return
		}
		s.showing = true
		native.OnShown = func() {
			answered.MarkShown()
			started()
		}
		option, err := s.w.ShowQuestion(win.Occurrence{ID: occurrence.ID(), Prompt: native})
		s.showing = false
		done <- reply{option, err}
	})
	r := <-done
	return r.option, r.err
}

// OwnerWindow is the window that owned the prompt the person just answered;
// the administrator prompt that follows a system-access once is owned by it
// too (FAC-H3).
func (s *trayWindowsSurface) OwnerWindow() uintptr { return s.w.Handle() }

// The presenter finds the owner through this method; keep the two in step.
var _ interface{ OwnerWindow() uintptr } = (*trayWindowsSurface)(nil)

func (s *trayWindowsSurface) Dismiss() {
	s.w.Do(func() {
		if s.showing {
			win.DismissActiveQuestion()
		}
	})
}

// observeTrayLoop presents pending permission questions one at a time.
// Applications own presentation of ordinary choices. It claims the session's
// presentation slot when a question becomes pending, after each presentation
// and after a session change; it waits on operator Observe (ASK-O18) for the
// next change and on presenter@1 ObserveLease while another lease holds the
// slot. A locked session waits for its unlock. An unreachable runtime is
// waited for through waitForRuntime.
func observeTrayLoop(ctx context.Context, presenter *questionPresenter, openQuestions func()) {
	var cursor, slot string
	// waiting holds the automatic questions observed pending and not yet
	// presented. A question the Book holds back from a claim, such as one
	// paced behind the same app's last popup, is claimed again when an
	// observation ends with no change.
	waiting := map[string]bool{}
	// requeue holds the questions whose answer ended unsent after their
	// window closed; again holds those taken from it and not yet claimed by
	// id.
	requeue := newQuestionRequeue()
	var again []string
	claim := true
	degraded := false
	unavailable := func(err error) {
		if !degraded {
			degraded = true
			slog.Warn("runtime unavailable; waiting for it: {cause}", "component", "native question prompts", "cause", err)
		}
	}
	for ctx.Err() == nil {
		changed := sessionChanged(presenter.session)
		if !presenter.session.Unlocked() {
			select {
			case <-ctx.Done():
				return
			case <-changed:
				claim = true
			}
			continue
		}
		var operator *askclient.Operator
		if claim {
			var exact string
			exact, again = nextRequeued(again, requeue)
			var step leaseStep
			result := withQuestionPopup(ctx, claimQuestionPopup, func(ctx context.Context) presentResult {
				step = presentLeasedQuestionFor(ctx, presenter, exact)
				return step.result
			})
			if ctx.Err() != nil {
				return
			}
			if step.state == leaseIdle && result.Err != nil {
				// The native popup lock itself failed.
				step.state = leaseUnavailable
			}
			operator = step.operator
			again = keepRequeued(again, exact, step.state)
			if step.state == leaseIdle && exact != "" {
				// The requeued question no longer waits; claim the next.
				continue
			}
			switch step.state {
			case leaseUnavailable:
				unavailable(result.Err)
				if waitForRuntime(ctx, changed) != nil {
					return
				}
				continue
			case leaseBusy:
				wait, cancel := untilSessionChange(ctx, changed)
				observation, err := awaitSlotRelease(wait, operator, "", slot)
				cancel()
				if err != nil && wait.Err() == nil {
					unavailable(err)
					if waitForRuntime(ctx, changed) != nil {
						return
					}
				}
				slot = observation.Next
				continue
			case leaseShown:
				if degraded {
					degraded = false
					slog.Info("native question prompts: runtime available", "component", "panel")
				}
				if result.Outcome != presentDeferred {
					delete(waiting, step.id)
				}
				shownID := step.id
				reportTrayResult(ctx, result, openQuestions, func() { requeue.add(shownID) })
				if result.Outcome != presentDeferred && result.Outcome != presentPermissions {
					continue
				}
			}
			claim = false
		}
		if operator == nil {
			read, cancel := context.WithTimeout(ctx, trayCallBudget)
			resolved, err := presenter.operator(read)
			cancel()
			native, ok := resolved.(*askclient.Operator)
			if err != nil || !ok {
				unavailable(err)
				claim = true
				if waitForRuntime(ctx, changed) != nil {
					return
				}
				continue
			}
			operator = native
		}
		wait, cancel := untilChangeOrWake(ctx, changed, requeue.Woken())
		observed, err := observeTray(wait, operator, presenter.permissionOperator, cursor, observeWaitMS(wait), nil)
		sessionMoved := wait.Err() != nil
		cancel()
		switch {
		case ctx.Err() != nil:
			return
		case sessionMoved:
			claim = true
			continue
		case err != nil:
			unavailable(err)
			claim = true
			if waitForRuntime(ctx, changed) != nil {
				return
			}
			continue
		}
		if degraded {
			degraded = false
			slog.Info("native question prompts: runtime available", "component", "panel")
		}
		cursor = observed.next
		for _, id := range observed.settled {
			delete(waiting, id)
		}
		for _, record := range observed.fresh {
			waiting[record.ID] = true
		}
		claim = len(observed.fresh) > 0 || observed.quiet && len(waiting) > 0
	}
}

// nextRequeued takes the requeued questions into again and returns the
// first one to claim by id, or "" for the Book's next question.
func nextRequeued(again []string, requeue *questionRequeue) (string, []string) {
	again = append(again, requeue.take()...)
	if len(again) == 0 {
		return "", again
	}
	return again[0], again[1:]
}

// keepRequeued puts exact back at the front of again when its claim found
// the slot busy or the runtime unavailable: the loop claims it again once
// the slot is free or the runtime answers.
func keepRequeued(again []string, exact string, state leaseState) []string {
	if exact == "" || state != leaseBusy && state != leaseUnavailable {
		return again
	}
	return append([]string{exact}, again...)
}

// reportTrayResult logs a presentation's failure and carries out its report:
// the Questions page or one notice. requeue shows the question again when
// an answer that ran on after its window closed ended unsent.
func reportTrayResult(ctx context.Context, result presentResult, openQuestions, requeue func()) {
	if result.Err != nil {
		if result.Outcome == presentFailed {
			slog.Warn("Could not show the question failed", "component", "Could not show the question", "cause", result.Err)
		} else {
			slog.Warn("question answer failed", "component", "question answer", "cause", result.Err)
		}
	}
	report := presenterResultReport(result)
	if report.OpenQuestions {
		openQuestions()
	}
	if report.Notice != nil {
		if err := postPresenterNotice(ctx, *report.Notice); err != nil {
			slog.Warn("presenter notice failed", "component", "presenter notice", "cause", err)
		}
	}
	if result.savePending() {
		followPendingSave(ctx, result, pendingSaveFollow{post: postPresenterNotice, requeue: requeue})
	}
}

// withQuestionPopup holds the session's native popup lock around present.
// The background loop waits for the lock as a Panel handoff does: a handed
// popup holds it while shown.
func withQuestionPopup(ctx context.Context, claim func(context.Context) (func(), error), present func(context.Context) presentResult) presentResult {
	release, err := claim(ctx)
	if err != nil {
		return presentResult{Outcome: presentUnavailable, Err: err}
	}
	defer release()
	return present(ctx)
}

// startSessionDuties runs the account's sign-in work that the presenter
// process carries with its presentation: it is the one OA program every
// sign-in starts in the person's session, and these duties raise questions
// and notices it presents. None of them draws.
func startSessionDuties(lifetime context.Context) {
	// Approved setup work left unfinished by a sign-out continues now.
	go func() {
		if err := resumeSetupStep(lifetime, launchSetupStep); err != nil {
			slog.Warn("resume setup failed", "component", "resume setup", "cause", err)
		}
	}()
	// An app's setup request (applications@3 RequestSetup) starts the
	// same step, naming the app.
	startSetupRequestWatch(lifetime)
	// After an install or an upgrade, Setup's picture engine serves this
	// version's picture models and OA's picture folder is a store the
	// router reads, with no Setup step.
	go reconcileSetupPictureEngine(lifetime)
	// After an upgrade, the hosted chat models run on this version's engine
	// with its lender and prompt cache, with no Setup step.
	go reconcileSetupModelHost(lifetime)
	// After a runtime upgrade, an enrolled agent connection still runs
	// the previous gateway; ask the person to update it.
	go func() {
		if err := raiseAgentHelperUpdatesAtLogin(lifetime, defaultAgentHelperNotices(), 30*time.Second); err != nil && lifetime.Err() == nil {
			slog.Warn("agent connection update notice failed", "component", "agent connection update notice", "cause", err)
		}
	}()
}
