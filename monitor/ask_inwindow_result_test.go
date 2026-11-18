package main

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	askclient "github.com/openabstractions/abstraction-asks/go/client"
	"github.com/openabstractions/abstraction-facade/go/grants"
	rightsclient "github.com/openabstractions/abstraction-rights/go/client"
)

// resultWindowSurface is the Windows Ask window's in-window answer as the
// presenter sees it (ASK-INWINDOW-RESULT): the person's click begins the
// occurrence's commit, the window waits up to the commit's bound for the
// result sentence and closes. The native window itself is tested in
// monitor/win (ask_inwindow_result_windows_test.go).
type resultWindowSurface struct {
	mu          sync.Mutex
	option      string
	beforeClick func()
	afterClose  func()
	windows     int
	sentence    string
	timedOut    bool
	waited      time.Duration
	dismissals  int
}

func (s *resultWindowSurface) Ask(occurrence bookOccurrence) (string, error) {
	s.mu.Lock()
	s.windows++
	s.mu.Unlock()
	if s.beforeClick != nil {
		s.beforeClick()
	}
	commit := occurrence.Commit()
	if commit == nil {
		return s.option, nil
	}
	clicked := time.Now()
	results := commit.begin(s.option)
	select {
	case sentence := <-results:
		s.mu.Lock()
		s.sentence = sentence
		s.mu.Unlock()
	case <-time.After(commit.wait):
		s.mu.Lock()
		s.timedOut = true
		s.mu.Unlock()
	}
	s.mu.Lock()
	s.waited = time.Since(clicked)
	s.mu.Unlock()
	if s.afterClose != nil {
		s.afterClose()
	}
	return s.option, nil
}

func (s *resultWindowSurface) Dismiss() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dismissals++
}

// Test 1 of the ticket: a hung commit. The window closes at its bound,
// shows no sentence and so no false success, and no second dialog opens.
func TestAskWindowHungCommitClosesAtBoundWithoutSuccess(t *testing.T) {
	record, operator := messagePermissionPresenterFixture(t)
	release := make(chan struct{})
	operator.beforeAnswer = func() { <-release }
	surface := &resultWindowSurface{option: "allow", afterClose: func() { close(release) }}
	presenter := nativeTypedPresenter(unlockedSession(), surface, operator, &fakePermissionRules{})
	presenter.budget = 200 * time.Millisecond
	result := presenter.present(t.Context(), record)
	if !surface.timedOut || surface.sentence != "" {
		t.Fatalf("a hung commit must close at the bound with no sentence: timedOut=%t sentence=%q", surface.timedOut, surface.sentence)
	}
	if bound := presenter.resultWait(); surface.waited < bound || surface.waited > bound+time.Second {
		t.Fatalf("window waited %v, bound %v", surface.waited, bound)
	}
	if result.ShownInWindow || surface.windows != 1 {
		t.Fatalf("shown=%t windows=%d", result.ShownInWindow, surface.windows)
	}
	if report := presenterResultReport(result); report.Notice != nil {
		t.Fatalf("a closed window must not be followed by a second popup: %+v", report)
	}
}

// Test 2 of the ticket: an answer given elsewhere while the window was open.
// The window closes at once with no line, and sends nothing.
func TestAskWindowReportsAnswerGivenElsewhere(t *testing.T) {
	for _, tc := range []struct {
		name, recorded, want string
		race                 bool
	}{
		// Another answerer or the Questions page answered before the click
		// was committed: the re-read finds the recorded option.
		{"before the re-read", "refuse", "", false},
		{"before the re-read allowed", "allow", "", false},
		// It landed between the re-read and the answer call: the answer
		// conflicts, and the question's record still names the option.
		{"after the re-read", "allow", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record, operator := messagePermissionPresenterFixture(t)
			elsewhere := func() {
				operator.mu.Lock()
				defer operator.mu.Unlock()
				answered := *operator.details.Question.Question.Record
				answered.Option, answered.Yes = tc.recorded, tc.recorded == "allow"
				answered.Answered = time.Now().UTC().Format(time.RFC3339Nano)
				operator.details.Question.Question.Record = &answered
				panel := askclient.AnswererOperator
				operator.details.Question.Question.AnsweredBy = &panel
			}
			surface := &resultWindowSurface{option: "refuse"}
			if tc.race {
				surface.option = "allow"
				var once sync.Once
				operator.beforeAnswer = func() { once.Do(elsewhere) }
			} else {
				surface.beforeClick = elsewhere
			}
			rules := &fakePermissionRules{}
			result := nativeTypedPresenter(unlockedSession(), surface, operator, rules).present(t.Context(), record)
			if surface.sentence != tc.want || surface.timedOut {
				t.Fatalf("sentence=%q timedOut=%t, want %q", surface.sentence, surface.timedOut, tc.want)
			}
			if len(rules.applied) != 0 || !tc.race && len(operator.answers) != 0 {
				t.Fatalf("an answer given elsewhere must change nothing: answers=%v rules=%v", operator.answers, rules.applied)
			}
			if result.ShownInWindow || surface.windows != 1 {
				t.Fatalf("shown=%t windows=%d result=%+v", result.ShownInWindow, surface.windows, result)
			}
			if report := presenterResultReport(result); report.Notice != nil || report.OpenQuestions {
				t.Fatalf("the window already reported the outcome: %+v", report)
			}
		})
	}
}

// Test 3 of the ticket: a timeout close. The Allow's save outlives the
// answer call: the window says nothing while it runs, closes at its own
// bound and opens no second dialog. The save's own outcome then gives its
// one notice: "Couldn't save that permission" when it ended unsaved, none
// when it saved.
func TestAskWindowTimeoutCloseOpensNoSecondDialog(t *testing.T) {
	for _, tc := range []struct {
		name        string
		edit        rightsclient.PolicyEditOutcome
		released    bool
		holdList    bool
		listErr     error
		listOutcome rightsclient.PolicyPageOutcome
		applyErr    error
		notices     int
	}{
		{name: "unsaved and released after the caller left", edit: rightsclient.PolicyEditOutcomeUnavailable, released: true, notices: 1},
		{name: "saved after the caller left", edit: rightsclient.PolicyEditOutcomeApplied, notices: 0},
		{name: "rules list failed after the caller left", holdList: true, listErr: errors.New("rights unavailable"), notices: 1},
		{name: "rules list not a page after the caller left", holdList: true, listOutcome: rightsclient.PolicyPageOutcomeUnavailable, notices: 1},
		{name: "apply failed and nothing released after the caller left", applyErr: errors.New("rights unavailable"), notices: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record, operator := messagePermissionPresenterFixture(t)
			release := make(chan struct{})
			hold := func() {
				<-release
				if tc.released {
					operator.release()
				}
			}
			rules := &fakePermissionRules{outcome: tc.edit, err: tc.applyErr, listErr: tc.listErr, listOutcome: tc.listOutcome}
			if tc.holdList {
				rules.onList = hold
			} else {
				rules.onApply = hold
			}
			surface := &resultWindowSurface{option: "allow", afterClose: func() { close(release) }}
			presenter := nativeTypedPresenter(unlockedSession(), surface, operator, rules)
			presenter.budget = 200 * time.Millisecond
			result := presenter.present(t.Context(), record)
			if !surface.timedOut || surface.sentence != "" || surface.windows != 1 || result.ShownInWindow {
				t.Fatalf("timedOut=%t sentence=%q windows=%d shown=%t", surface.timedOut, surface.sentence, surface.windows, result.ShownInWindow)
			}
			if report := presenterResultReport(result); report.Notice != nil || report.OpenQuestions {
				t.Fatalf("a caller whose time ended reported the save: %+v", report)
			}
			var notices []presenterNotice
			<-followPendingSave(t.Context(), result, func(_ context.Context, n presenterNotice) error {
				notices = append(notices, n)
				return nil
			})
			if len(notices) != tc.notices || tc.notices == 1 && notices[0].Title != grants.PermissionNotSavedTitle {
				t.Fatalf("notices after the save ended: %+v", notices)
			}
			if surface.windows != 1 {
				t.Fatalf("a second dialog opened: %d", surface.windows)
			}
		})
	}
}

// The person's own answer closes the window at once with no answered state.
// Only a click that changed nothing, an unsaved Allow, keeps its line, and
// that line replaces the notice that followed an unsaved Allow.
func TestAskWindowShowsMessagePermissionResult(t *testing.T) {
	for _, tc := range []struct {
		name, option string
		rules        func(*fakePermissionOperator) *fakePermissionRules
		want         string
	}{
		{"allowed", "allow", func(*fakePermissionOperator) *fakePermissionRules { return &fakePermissionRules{} }, ""},
		{"refused", "refuse", func(*fakePermissionOperator) *fakePermissionRules { return &fakePermissionRules{} }, ""},
		{"not saved", "allow", func(o *fakePermissionOperator) *fakePermissionRules {
			return &fakePermissionRules{outcome: rightsclient.PolicyEditOutcomeUnavailable, onApply: o.release}
		}, "Claude will ask again because the permission couldn't be saved."},
		{"unconfirmed", "allow", func(*fakePermissionOperator) *fakePermissionRules {
			return &fakePermissionRules{err: context.DeadlineExceeded}
		}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record, operator := messagePermissionPresenterFixture(t)
			surface := &resultWindowSurface{option: tc.option}
			presenter := nativeTypedPresenter(unlockedSession(), surface, operator, tc.rules(operator))
			result := presenter.present(t.Context(), record)
			if surface.sentence != tc.want || result.ShownInWindow != (tc.want != "") || surface.windows != 1 {
				t.Fatalf("sentence=%q shown=%t windows=%d, want %q", surface.sentence, result.ShownInWindow, surface.windows, tc.want)
			}
			if report := presenterResultReport(result); tc.want != "" && report.Notice != nil || report.OpenQuestions {
				t.Fatalf("the window's sentence is the one report: %+v", report)
			}
			if len(operator.answers) != 1 || operator.answers[0] != record.ID+":"+tc.option {
				t.Fatalf("answers=%v", operator.answers)
			}
		})
	}
}

// The watcher must not read the window's own answer as one given elsewhere
// and close the window before its result shows.
func TestAskWindowOwnAnswerIsNotDismissedByTheWatch(t *testing.T) {
	record, operator := messagePermissionPresenterFixture(t)
	surface := &resultWindowSurface{option: "allow", beforeClick: func() { time.Sleep(30 * time.Millisecond) }}
	presenter := nativeTypedPresenter(unlockedSession(), surface, operator, &fakePermissionRules{})
	operator.observedBy(presenter)
	presenter.present(t.Context(), record)
	if surface.sentence != "" || surface.dismissals != 0 {
		t.Fatalf("sentence=%q dismissals=%d", surface.sentence, surface.dismissals)
	}
}

// An ordinary first-use answer closes the window at once with no line.
func TestAskWindowShowsFirstUseResult(t *testing.T) {
	record := pendingFixture()
	details := typedPresenterDetails(t, record, askclient.PermissionTarget{Account: "S-1-5-21-test", Program: record.About, Action: "abstraction.model/lookup", Resource: "hf"})
	for _, tc := range []struct{ option, want string }{
		{"allow", ""},
		{"refuse", ""},
	} {
		t.Run(tc.option, func(t *testing.T) {
			operator := &fakeOperator{records: []askclient.RecordMetadata{record}, details: map[string]askclient.QuestionDetails{record.ID: details}}
			surface := &resultWindowSurface{option: tc.option}
			presenter := testPresenter(unlockedSession(), surface, operator, &fakeRules{})
			presenter.operator = func(context.Context) (presenterOperator, error) { return answeredDetailsOperator{operator}, nil }
			result := presenter.present(t.Context(), record)
			if surface.sentence != tc.want || result.ShownInWindow || len(operator.sent()) != 1 {
				t.Fatalf("sentence=%q shown=%t sent=%v result=%+v", surface.sentence, result.ShownInWindow, operator.sent(), result)
			}
		})
	}
}

// answeredDetailsOperator reads a question's details with its current
// record, answered or not, as the service does after an answer.
type answeredDetailsOperator struct{ *fakeOperator }

func (o answeredDetailsOperator) ReadQuestionAskerContext(ctx context.Context, id string) (askclient.QuestionAsker, error) {
	asker, err := o.fakeOperator.ReadQuestionAskerContext(ctx, id)
	if err != nil {
		return asker, err
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, record := range o.records {
		if record.ID == id {
			current := record
			asker.Details.Question.Question.Record = &current
		}
	}
	return asker, nil
}

// A surface that never begins the commit, such as the macOS bridge until it
// gains the in-window result, keeps the presenter's own answer.
func TestAskWindowAbsentKeepsPresenterAnswer(t *testing.T) {
	record, operator := messagePermissionPresenterFixture(t)
	rules := &fakePermissionRules{}
	result := nativeTypedPresenter(unlockedSession(), &fakeSurface{option: "allow"}, operator, rules).present(t.Context(), record)
	if result.Outcome != presentAnswered || result.ShownInWindow || len(rules.applied) != 1 {
		t.Fatalf("result=%+v applied=%v", result, rules.applied)
	}
}

func TestAnswerResultSentences(t *testing.T) {
	answered := func(option string) askclient.OperatorDecision {
		return askclient.OperatorDecision{Outcome: askclient.OperatorDecisionOutcomeAnswered, Record: &askclient.RecordMetadata{ID: "q", Option: option}}
	}
	applied := &rightsclient.SelectorEdit{Outcome: rightsclient.PolicyEditOutcomeApplied}
	typed := func(option string, edit *rightsclient.SelectorEdit) presentResult {
		return presentResult{Outcome: presentAnswered, TypedAnswered: &grants.PermissionAnswered{Decision: answered(option), Edit: edit}}
	}
	for _, tc := range []struct {
		name, app, option string
		result            presentResult
		message, want     string
	}{
		{"allowed", "ComfyUI", "allow", typed("allow", applied), "", ""},
		{"once", "OpenCode", "once", presentResult{Outcome: presentAnswered, Answered: grants.Answered{Decision: answered("once")}}, "", ""},
		{"refused", "ComfyUI", "refuse", typed("refuse", nil), "", ""},
		{"not written", "ComfyUI", "allow", typed("allow", nil), "", ""},
		{"no app", "", "allow", typed("allow", applied), "", ""},
		{"no longer waiting", "ComfyUI", "allow", presentResult{Outcome: presentStale, Stale: askclient.OperatorDecisionOutcomeUnknown}, "", "ComfyUI's request is no longer waiting; nothing was changed."},
		{"changed", "ComfyUI", "allow", presentResult{Outcome: presentStale, Stale: askclient.OperatorDecisionOutcomeConflict}, "", "ComfyUI's request changed while it was open; nothing was changed."},
		{"unavailable", "ComfyUI", "allow", presentResult{Outcome: presentUnavailable, Err: context.DeadlineExceeded}, "", "Couldn't confirm your answer for ComfyUI."},
		{"answer call failed", "ComfyUI", "allow", presentResult{Outcome: presentAnswered, Err: context.DeadlineExceeded}, "", "Couldn't confirm your answer for ComfyUI."},
		{"conflict without record", "ComfyUI", "allow", presentResult{Outcome: presentAnswered, Answered: grants.Answered{Decision: askclient.OperatorDecision{Outcome: askclient.OperatorDecisionOutcomeConflict}}}, "", "ComfyUI's request changed while it was open; nothing was changed."},
		{"deferred", "ComfyUI", "allow", presentResult{Outcome: presentDeferred}, "", ""},
		{"other option", "ComfyUI", "repair", presentResult{Outcome: presentAnswered, Answered: grants.Answered{Decision: answered("repair")}}, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := answerResultSentence(tc.app, tc.option, tc.result)
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
			if got != "" && (strings.Count(got, ".") != 1 || !strings.HasSuffix(got, ".")) {
				t.Fatalf("one sentence: %q", got)
			}
		})
	}
}
