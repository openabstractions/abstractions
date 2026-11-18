package main

import (
	"context"
	"io"
	"sync"
	"testing"
	"time"

	askclient "github.com/openabstractions/abstraction-asks/go/client"
	"github.com/openabstractions/abstraction-facade/go/grants"
	rightsclient "github.com/openabstractions/abstraction-rights/go/client"
)

// resultWindowSurface is the Windows Ask window's answer as the presenter
// sees it: the person's click begins the occurrence's commit, and the window
// closes when the commit hands it the empty sentence. It waits for that
// sentence no longer than wait, the presenter's call budget; a sentence that
// comes later leaves timedOut set. The native window itself is tested in
// monitor/win (ask_inwindow_result_windows_test.go).
type resultWindowSurface struct {
	mu          sync.Mutex
	option      string
	wait        time.Duration
	beforeClick func()
	afterClose  func()
	windows     int
	sentence    string
	timedOut    bool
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
	results := commit.begin(s.option)
	wait := s.wait
	if wait <= 0 {
		wait = trayAnswerBudget
	}
	select {
	case sentence := <-results:
		s.mu.Lock()
		s.sentence = sentence
		s.mu.Unlock()
	case <-time.After(wait):
		s.mu.Lock()
		s.timedOut = true
		s.mu.Unlock()
	}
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

func (s *resultWindowSurface) closedAtOnce() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.timedOut && s.sentence == "" && s.windows == 1
}

// shortPresenterBudget is a presenter call budget that a held reply outlives
// at once: the tests release the reply only after twice this budget passed.
const shortPresenterBudget = 50 * time.Millisecond

// heldPastBudget closes release after the window closed and the presenter's
// call budget has passed twice over, so the held call outlives every limit
// the answer had.
func heldPastBudget(p *questionPresenter, release chan struct{}) func() {
	return func() {
		go func() {
			twice := 2 * p.callBudget()
			<-time.After(twice)
			close(release)
		}()
	}
}

// collectNotices waits for the answer's own outcome and returns it with the
// notices the presenter's follower posted for it.
func collectNotices(t *testing.T, result presentResult) (presentResult, []presenterNotice) {
	t.Helper()
	end := awaitAnswer(t.Context(), result)
	ended := make(chan presentResult, 1)
	ended <- end
	var notices []presenterNotice
	<-followPendingSave(t.Context(), presentResult{Later: ended, Requester: result.Requester}, pendingSaveFollow{post: func(_ context.Context, n presenterNotice) error {
		notices = append(notices, n)
		return nil
	}})
	return end, notices
}

// The reply to the person's Allow comes after the presenter's call budget.
// The window closes at once, the question presenter returns while the reply
// is held, and the Allow is saved with no notice.
func TestAskWindowClosesAtOnceWhileTheAnswerReplyIsHeld(t *testing.T) {
	record, operator := messagePermissionPresenterFixture(t)
	release := make(chan struct{})
	operator.afterAnswer = func() error { <-release; return nil }
	rules := &fakePermissionRules{}
	surface := &resultWindowSurface{option: "allow"}
	presenter := nativeTypedPresenter(unlockedSession(), surface, operator, rules)
	presenter.budget = shortPresenterBudget
	surface.wait = presenter.budget
	surface.afterClose = heldPastBudget(presenter, release)
	result := presenter.present(t.Context(), record)
	if !surface.closedAtOnce() {
		t.Fatalf("the window must close on the click: timedOut=%t sentence=%q windows=%d", surface.timedOut, surface.sentence, surface.windows)
	}
	if report := presenterResultReport(result); report.Notice != nil || report.OpenQuestions {
		t.Fatalf("a running answer reported before it ended: %+v", report)
	}
	end, notices := collectNotices(t, result)
	if len(notices) != 0 {
		t.Fatalf("a saved Allow posted notices: %+v", notices)
	}
	if end.TypedAnswered == nil || end.TypedAnswered.Edit == nil || end.TypedAnswered.Edit.Outcome != rightsclient.PolicyEditOutcomeApplied || len(rules.applied) != 1 {
		t.Fatalf("the held Allow must be saved: end=%+v applied=%v", end, rules.applied)
	}
}

// The rights save of the person's Allow takes longer than the presenter's
// call budget. The window closes at once and the Allow is saved once.
func TestAskWindowClosesAtOnceWhileTheSaveIsHeld(t *testing.T) {
	record, operator := messagePermissionPresenterFixture(t)
	release := make(chan struct{})
	rules := &fakePermissionRules{onApply: func() { <-release }}
	surface := &resultWindowSurface{option: "allow"}
	presenter := nativeTypedPresenter(unlockedSession(), surface, operator, rules)
	presenter.budget = shortPresenterBudget
	surface.wait = presenter.budget
	surface.afterClose = heldPastBudget(presenter, release)
	result := presenter.present(t.Context(), record)
	if !surface.closedAtOnce() {
		t.Fatalf("the window must close on the click: timedOut=%t sentence=%q", surface.timedOut, surface.sentence)
	}
	end, notices := collectNotices(t, result)
	if len(notices) != 0 {
		t.Fatalf("a saved Allow posted notices: %+v", notices)
	}
	if end.Err != nil || end.TypedAnswered == nil || end.TypedAnswered.Edit == nil || end.TypedAnswered.Edit.Outcome != rightsclient.PolicyEditOutcomeApplied || len(rules.applied) != 1 {
		t.Fatalf("the held save must end saved: end=%+v applied=%v", end, rules.applied)
	}
}

// The runtime records the Allow and its reply is lost. The presenter reads
// the question again, finds the Allow it sent, and saves it without a second
// answer.
func TestAskWindowSavesAnAllowWhoseReplyWasLost(t *testing.T) {
	record, operator := messagePermissionPresenterFixture(t)
	var once sync.Once
	operator.afterAnswer = func() error {
		lost := error(nil)
		once.Do(func() { lost = io.ErrUnexpectedEOF })
		return lost
	}
	rules := &fakePermissionRules{}
	surface := &resultWindowSurface{option: "allow"}
	presenter := nativeTypedPresenter(unlockedSession(), surface, operator, rules)
	result := presenter.present(t.Context(), record)
	if !surface.closedAtOnce() {
		t.Fatalf("the window must close on the click: timedOut=%t sentence=%q", surface.timedOut, surface.sentence)
	}
	end, notices := collectNotices(t, result)
	if len(notices) != 0 {
		t.Fatalf("a saved Allow posted notices: %+v", notices)
	}
	if end.Err != nil || len(rules.applied) != 1 || len(operator.answers) != 1 {
		t.Fatalf("the recorded Allow must be saved once: end=%+v applied=%v answers=%v", end, rules.applied, operator.answers)
	}
}

// A save the runtime refuses and releases gives exactly one notice, with
// its existing words.
func TestAskWindowRefusedSaveGivesOneNotice(t *testing.T) {
	record, operator := messagePermissionPresenterFixture(t)
	rules := &fakePermissionRules{outcome: rightsclient.PolicyEditOutcomeUnavailable, onApply: operator.release}
	surface := &resultWindowSurface{option: "allow"}
	presenter := nativeTypedPresenter(unlockedSession(), surface, operator, rules)
	result := presenter.present(t.Context(), record)
	if !surface.closedAtOnce() {
		t.Fatalf("the window must close on the click: sentence=%q", surface.sentence)
	}
	_, notices := collectNotices(t, result)
	if len(notices) != 1 || notices[0].Title != grants.PermissionNotSavedTitle || notices[0].Body != grants.PermissionNotSavedBody("Claude") {
		t.Fatalf("notices=%+v", notices)
	}
}

// The person's answers close the window at once; the answer is recorded.
func TestAskWindowClosesAtOnceForEveryAnswer(t *testing.T) {
	for _, option := range []string{"allow", "refuse"} {
		t.Run(option, func(t *testing.T) {
			record, operator := messagePermissionPresenterFixture(t)
			surface := &resultWindowSurface{option: option}
			result := nativeTypedPresenter(unlockedSession(), surface, operator, &fakePermissionRules{}).present(t.Context(), record)
			if !surface.closedAtOnce() {
				t.Fatalf("sentence=%q timedOut=%t", surface.sentence, surface.timedOut)
			}
			awaitAnswer(t.Context(), result)
			if len(operator.answers) != 1 || operator.answers[0] != record.ID+":"+option {
				t.Fatalf("answers=%v", operator.answers)
			}
		})
	}
}

// An answer given elsewhere while the window was open: the window closes at
// once, nothing is changed and nothing is reported.
func TestAskWindowReportsAnswerGivenElsewhere(t *testing.T) {
	for _, tc := range []struct {
		name, recorded string
		race           bool
	}{
		{"before the re-read", "refuse", false},
		{"before the re-read allowed", "allow", false},
		{"after the re-read", "allow", true},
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
			if !surface.closedAtOnce() {
				t.Fatalf("sentence=%q timedOut=%t", surface.sentence, surface.timedOut)
			}
			if _, notices := collectNotices(t, result); len(notices) != 0 {
				t.Fatalf("an answer given elsewhere posted notices: %+v", notices)
			}
			if len(rules.applied) != 0 || !tc.race && len(operator.answers) != 0 {
				t.Fatalf("an answer given elsewhere must change nothing: answers=%v rules=%v", operator.answers, rules.applied)
			}
		})
	}
}

// The watcher must not read the window's own answer as one given elsewhere.
func TestAskWindowOwnAnswerIsNotDismissedByTheWatch(t *testing.T) {
	record, operator := messagePermissionPresenterFixture(t)
	surface := &resultWindowSurface{option: "allow"}
	presenter := nativeTypedPresenter(unlockedSession(), surface, operator, &fakePermissionRules{})
	operator.observedBy(presenter)
	awaitAnswer(t.Context(), presenter.present(t.Context(), record))
	if surface.sentence != "" || surface.dismissals != 0 {
		t.Fatalf("sentence=%q dismissals=%d", surface.sentence, surface.dismissals)
	}
}

// A first-use answer closes the window at once and writes its rule, also
// when the reply to the answer comes after the presenter's call budget.
func TestAskWindowFirstUseClosesAtOnceAndWritesItsRule(t *testing.T) {
	record := pendingFixture()
	details := typedPresenterDetails(t, record, askclient.PermissionTarget{Account: "S-1-5-21-test", Program: record.About, Action: "abstraction.model/lookup", Resource: "hf"})
	for _, option := range []string{"allow", "refuse"} {
		t.Run(option, func(t *testing.T) {
			operator := &fakeOperator{records: []askclient.RecordMetadata{record}, details: map[string]askclient.QuestionDetails{record.ID: details}}
			release := make(chan struct{})
			operator.beforeAnswer = func() { <-release }
			rules := &fakeRules{}
			surface := &resultWindowSurface{option: option}
			presenter := testPresenter(unlockedSession(), surface, operator, rules)
			presenter.budget = shortPresenterBudget
			surface.wait = presenter.budget
			surface.afterClose = heldPastBudget(presenter, release)
			presenter.operator = func(context.Context) (presenterOperator, error) { return answeredDetailsOperator{operator}, nil }
			result := presenter.present(t.Context(), record)
			if !surface.closedAtOnce() {
				t.Fatalf("sentence=%q timedOut=%t", surface.sentence, surface.timedOut)
			}
			end := awaitAnswer(t.Context(), result)
			if end.Err != nil || len(operator.sent()) != 1 {
				t.Fatalf("end=%+v sent=%v", end, operator.sent())
			}
			if option == "allow" && end.Answered.Edit == nil {
				t.Fatalf("the Allow's rule was not written: %+v", end.Answered)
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
	if result.Outcome != presentAnswered || len(rules.applied) != 1 {
		t.Fatalf("result=%+v applied=%v", result, rules.applied)
	}
}
