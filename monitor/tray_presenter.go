package main

import (
	"context"
	"errors"
	"github.com/openabstractions/abstraction-asks/go/typedpermission"
	"github.com/openabstractions/abstraction-facade/go-core/redact"
	"log"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	askclient "github.com/openabstractions/abstraction-asks/go/client"
	facade "github.com/openabstractions/abstraction-facade/go"
	"github.com/openabstractions/abstraction-facade/go-core/protected"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/grants"
	rightsclient "github.com/openabstractions/abstraction-rights/go/client"
	"github.com/openabstractions/abstraction-router/go/hostedcatalogue"
)

// presenterOperator is the public asks operator surface the native prompt
// uses (ASK-O2, ASK-O3, ASK-O7). The runtime binds the Panel's program from
// its own peer proof and authorizes it as an operator (ASK-O1); the presenter
// sends no identity or authority claim of its own.
type presenterOperator interface {
	typedpermission.DetailsReader
	ReadAttributedQuestionContext(context.Context, string) (askclient.AttributedQuestion, error)
	ListAllQuestionsContext(ctx context.Context) ([]askclient.RecordMetadata, error)
	AnswerQuestionIfPendingContext(ctx context.Context, id, option string) (askclient.OperatorDecision, error)
}

// presenterSession reports the interactive session the prompt is shown in.
// Revision advances on every lock, so a prompt shown across a lock and unlock
// is recognized as interrupted even when the session is unlocked again.
type presenterSession interface {
	Revision() uint64
	Unlocked() bool
}

// errPromptNotShown is a surface's report that the prompt was never shown,
// such as when the secure desktop, a screen saver or a disconnected session
// holds the input desktop at that moment. The question is deferred.
var errPromptNotShown = errors.New("the permission prompt was not shown: the session is not on its interactive desktop")

// presenterSurface shows one Book occurrence in the native question style and
// blocks until the person answers or closes it. An empty option is a close,
// never an answer. A prompt that could not be shown returns errPromptNotShown.
// Dismiss closes the prompt that is open, if any.
type presenterSurface interface {
	Ask(bookOccurrence) (option string, err error)
	Dismiss()
}

// questionPresenter owns the decisions of the native permission prompt:
// present only in an unlocked session, defer across a lock, re-read the
// question before answering (ASK-O6), and send the person's option through
// the public operator API.
type questionPresenter struct {
	session         presenterSession
	surface         presenterSurface
	operator        func(context.Context) (presenterOperator, error)
	choices         func(context.Context) (presenterChoiceOperator, error)
	choiceNow       func() time.Time
	permissions     func(context.Context) (presenterPermissionOperator, error)
	permissionRules func() grants.PermissionRuleOperator
	rules           func() grants.RuleOperator
	// launch starts the protected-operation helper after the person's once,
	// owned by the answered prompt's window; nil uses launchSystemAccess.
	// Tests replace it.
	launch        func(owner uintptr, operation, ticket string)
	programRepair func() error
	// notice posts the sentence that confirms an answer about an unsigned
	// program; nil uses postAnswerNotice. Tests replace it.
	notice func(ctx context.Context, title, body string) error
	// spend reads a credential's service and daily limit for the
	// first-spend question (first_spend_question.go); nil keeps the
	// credential's generic words. Tests replace it.
	spend func(ctx context.Context, credential string) (spendLimit, bool)
	// questionGrants reads the full list an app's question shows for its
	// Details; nil keeps the lines the question's slots hold.
	questionGrants     func(ctx context.Context, id string) ([]applications.QuestionGrantLine, error)
	providerForms      providerFormFactory
	providerComplete   func(context.Context, askclient.RecordMetadata, *askclient.PermissionRequest) error
	permissionFailures chan<- map[string]string
	// shown records the words of each question window as the person reads
	// them (popupWindowRecord); nil records nothing.
	shown   func(ctx context.Context, attrs map[string]string)
	account string
	budget  time.Duration
	// resultHold is how long the Ask window shows an answer's result; zero
	// uses askResultHold. Tests shorten it.
	resultHold time.Duration
}

// presentOutcome is what became of one pending question.
type presentOutcome int

const (
	// presentDeferred: the session was locked before or while the prompt was
	// shown. Nothing was sent; the question is presented again after unlock.
	presentDeferred presentOutcome = iota
	// presentClosed: the person closed the prompt without choosing.
	presentClosed
	// presentStale: the question was dismissed, answered elsewhere or changed
	// while shown. Nothing was sent; Stale carries the operator outcome.
	presentStale
	// presentUnavailable: the question could not be re-read. Nothing was sent.
	presentUnavailable
	// presentAnswered: the option was sent; Answered carries the service's
	// typed decision and any first-use rule edit.
	presentAnswered
	// presentFailed: the native prompt could not be shown.
	presentFailed
	// presentPermissions: the pending question is available in Permissions.
	presentPermissions
)

type presentResult struct {
	Outcome       presentOutcome
	Stale         askclient.OperatorDecisionOutcome
	Answered      grants.Answered
	TypedAnswered *grants.PermissionAnswered
	// ClosedElsewhere is set when the prompt closed because the question
	// changed while it was open.
	ClosedElsewhere bool
	Err             error
	// Requester is the asking app's title for a permission notice.
	Requester string
	// Provider is the hosted provider a failed connection names, when the
	// question connected one.
	Provider string
	// Recorded is the option another answerer recorded, when the re-read
	// before answering found the question answered elsewhere.
	Recorded string
	// ShownInWindow is set when the Ask window showed this result's sentence
	// before it closed (ASK-INWINDOW-RESULT); no notice repeats it.
	ShownInWindow bool
}

// askResultHold is how long the Ask window shows the result sentence before
// it closes.
const askResultHold = 3 * time.Second

// answerCommit records the person's answer while the Ask window stays open
// with its buttons disabled (ASK-INWINDOW-RESULT, architect ruling
// "same-window confirmation owner", 2026-11-07). The window calls begin once
// with the chosen option. The presenter reads the result through finish after
// the window has closed. A surface that never calls begin leaves the answer
// to the presenter, as before.
type answerCommit struct {
	record     func(option string) (presentResult, string)
	wait, hold time.Duration
	started    atomic.Bool
	sentence   chan string
	done       chan struct{}
	result     presentResult
	text       string
}

func newAnswerCommit(wait, hold time.Duration, record func(option string) (presentResult, string)) *answerCommit {
	return &answerCommit{record: record, wait: wait, hold: hold, sentence: make(chan string, 1), done: make(chan struct{})}
}

// begin starts recording option and returns the channel that carries the
// result sentence. It returns at once, and nil on any later call.
func (c *answerCommit) begin(option string) <-chan string {
	if c == nil || !c.started.CompareAndSwap(false, true) {
		return nil
	}
	go func() {
		defer close(c.done)
		c.result, c.text = c.record(option)
		if c.result.savePending() {
			// The window says nothing while the save runs and closes at
			// its own bound.
			c.text = ""
			return
		}
		c.sentence <- c.text
	}()
	return c.sentence
}

// finish waits for a begun commit and returns its result; ok is false when
// the window committed nothing. A sentence the window did not take, because
// it closed at its wait bound first, was never shown.
func (c *answerCommit) finish() (presentResult, bool) {
	if c == nil || !c.started.Load() {
		return presentResult{}, false
	}
	<-c.done
	select {
	case <-c.sentence:
	default:
		c.result.ShownInWindow = c.text != ""
	}
	return c.result, true
}

// resultWait bounds the Ask window's wait for a committed answer: the answer
// call's own budget and one second for the re-read and the window's tick.
func (p *questionPresenter) resultWait() time.Duration { return p.callBudget() + time.Second }

func (p *questionPresenter) resultHoldFor() time.Duration {
	if p.resultHold > 0 {
		return p.resultHold
	}
	return askResultHold
}

// answerResultSentence is the one line the Ask window shows after the
// person's answer, naming the app. It is empty, and the window closes at
// once, for every answer that took effect and for a question already
// answered elsewhere. It keeps a line only when the click changed nothing.
func answerResultSentence(app, option string, result presentResult) string {
	if app == "" {
		app = "The app"
	}
	couldNotConfirm := "Couldn't confirm your answer for " + app + "."
	noLongerWaiting := app + "'s request is no longer waiting; nothing was changed."
	changed := app + "'s request changed while it was open; nothing was changed."
	switch result.Outcome {
	case presentStale:
		switch {
		case result.Recorded != "":
			return ""
		case result.Stale == askclient.OperatorDecisionOutcomeUnknown:
			return noLongerWaiting
		case result.Stale == askclient.OperatorDecisionOutcomeConflict:
			return changed
		}
		return couldNotConfirm
	case presentUnavailable:
		if result.Recorded != "" {
			return ""
		}
		return couldNotConfirm
	case presentAnswered:
	default:
		return ""
	}
	decision, effect := answeredEffect(result, option)
	switch decision.Outcome {
	case askclient.OperatorDecisionOutcomeAnswered:
	case askclient.OperatorDecisionOutcomeConflict:
		if decision.Record != nil || result.Recorded != "" {
			return ""
		}
		return changed
	case askclient.OperatorDecisionOutcomeUnknown:
		return noLongerWaiting
	default:
		return couldNotConfirm
	}
	if decision.Record == nil {
		return couldNotConfirm
	}
	if option == "allow" && effect == answerReleased {
		return app + " will ask again because the permission couldn't be saved."
	}
	return ""
}

type answerEffect int

const (
	answerSaved answerEffect = iota
	// answerReleased: the owner could not save the Allow and released the
	// answer; the app asks again.
	answerReleased
	// answerUnconfirmed: the effect's outcome is unknown.
	answerUnconfirmed
	// answerNotWritten: the answer is recorded and its rule is not written
	// yet; it is written on the app's next try.
	answerNotWritten
)

// answeredEffect is the recorded decision and what became of an Allow's
// permission, read as presenterResultReport reads them.
func answeredEffect(result presentResult, option string) (askclient.OperatorDecision, answerEffect) {
	if typed := result.TypedAnswered; typed != nil {
		switch {
		case typed.NotSaved:
			return typed.Decision, answerReleased
		case typedPermissionEffectUnconfirmed(*typed, result.Err):
			return typed.Decision, answerUnconfirmed
		case option == "allow" && (typed.Edit == nil || typed.Edit.Outcome != rightsclient.PolicyEditOutcomeApplied):
			return typed.Decision, answerNotWritten
		}
		return typed.Decision, answerSaved
	}
	answered := result.Answered
	switch {
	case answered.NotSaved:
		return answered.Decision, answerReleased
	case result.Err != nil || answered.RuleOutcome == "unavailable" ||
		answered.Edit != nil && answered.Edit.Outcome == rightsclient.PolicyEditOutcomeUnavailable:
		return answered.Decision, answerUnconfirmed
	case answered.RuleOutcome == grants.RuleCompleted:
		return answered.Decision, answerSaved
	case answered.RuleOutcome != "" || answered.Rule != nil && (answered.Edit == nil || answered.Edit.Outcome != rightsclient.PolicyEditOutcomeApplied):
		return answered.Decision, answerNotWritten
	}
	return answered.Decision, answerSaved
}

// defaultPresenterOperator resolves the asks operator of the local runtime.
func defaultPresenterOperator(ctx context.Context) (presenterOperator, error) {
	return panelMachine().ResolveAsksOperator(ctx, facade.Requirements{Scope: facade.ScopeLocal})
}

// present shows record when the session allows it and reports the outcome.
// It never sends an answer for a question the person did not see as it now is.
func (p *questionPresenter) present(ctx context.Context, record askclient.RecordMetadata) presentResult {
	return p.presentProviderMode(ctx, record, false)
}

func (p *questionPresenter) presentProviderMode(ctx context.Context, record askclient.RecordMetadata, retryMode bool) presentResult {
	if err := ctx.Err(); err != nil {
		return presentResult{Outcome: presentUnavailable, Err: err}
	}
	if record.Key == asksTypedPermissionKey {
		result := p.presentPermission(ctx, record)
		if p.permissionFailures != nil {
			if attrs := permissionCompletionFailure(result); attrs != nil {
				select {
				case p.permissionFailures <- attrs:
				default: // A busy Logging sink never delays the person's report.
				}
			}
		}
		return result
	}
	if !p.session.Unlocked() {
		return presentResult{Outcome: presentDeferred}
	}
	revision := p.session.Revision()
	// The feed's position is read before the question, so a prompt for a
	// question answered or dismissed elsewhere closes on that change.
	feed, watched := p.questionFeed(ctx)
	var content askclient.QuestionContent
	var checked presentResult
	if retryMode {
		content, checked = p.readProviderRetryQuestion(ctx, record)
	} else {
		content, checked = p.readShownQuestion(ctx, record)
	}
	if checked.Outcome != presentAnswered {
		return checked
	}
	if p.session.Revision() != revision || !p.session.Unlocked() {
		return presentResult{Outcome: presentDeferred}
	}
	asker := content.Question
	details := asker.Details
	prompt := trayQuestionViewForContent(record, publisherOfRead(details.Question.Question).forPrompt(machineProgramTitler(ctx)), details.Permission, asker.Program, content.Content)
	if prompt.panelOnly {
		return presentResult{Outcome: presentPermissions}
	}
	prompt = selfRegisteredFullList(ctx, prompt, record, content.Content, p.questionGrants)
	prompt = firstSpendPrompt(ctx, prompt, details.Permission, p.spend)
	var providerAnswered *presentResult
	var providerPermission *presentResult
	var providerRecorded *presentResult
	if retryMode {
		providerRecorded = &presentResult{Outcome: presentAnswered, Answered: grants.Answered{Decision: askclient.OperatorDecision{Outcome: askclient.OperatorDecisionOutcomeAnswered, Record: content.Question.Details.Question.Question.Record}}}
	}
	var providerFailure error
	var providerOwnGrant atomic.Bool
	providerQuestion := providerPairPermission(details.Permission)
	if providerQuestion && p.providerForms == nil {
		return presentResult{Outcome: presentUnavailable, Err: errProviderConnectionChanged}
	}
	if p.providerForms != nil {
		form, err := p.providerForms(ctx, details.Permission, func(ctx context.Context) error {
			if p.session.Revision() != revision || !p.session.Unlocked() {
				return errProviderConnectionChanged
			}
			if providerRecorded != nil {
				return p.recheckProviderAnswer(ctx, record, details.Permission, revision)
			} else {
				current, checked := p.readShownQuestion(ctx, record)
				if checked.Outcome != presentAnswered || !samePermissionTargets(details.Permission, current.Question.Details.Permission) {
					return errProviderConnectionChanged
				}
			}
			return nil
		}, func(ctx context.Context) error {
			providerOwnGrant.Store(true)
			var result presentResult
			if providerRecorded == nil {
				result = p.answer(ctx, record, details.Permission, "allow", revision, true)
				if result.Outcome == presentAnswered && result.Answered.Decision.Outcome == askclient.OperatorDecisionOutcomeAnswered && result.Answered.Decision.Record != nil && result.Answered.Decision.Record.ID == record.ID && result.Answered.Decision.Record.Option == "allow" {
					providerRecorded = &result
				}
			}
			if providerRecorded != nil {
				result = p.retryProviderAllow(ctx, record, details.Permission, revision)
			}
			if result.Err != nil || result.Outcome != presentAnswered || result.Answered.Decision.Outcome != askclient.OperatorDecisionOutcomeAnswered || result.Answered.Edit == nil || result.Answered.Edit.Outcome.String() != "applied" && result.Answered.RuleOutcome != grants.RuleCompleted {
				return errProviderConnectionChanged
			}
			providerPermission = &result
			return nil
		})
		if err != nil {
			return presentResult{Outcome: presentUnavailable, Err: err}
		}
		if providerQuestion && form == nil {
			return presentResult{Outcome: presentUnavailable, Err: errProviderConnectionChanged}
		}
		if form != nil {
			providerQuestion = true
			choices := slices.DeleteFunc(slices.Clone(prompt.Choices), func(choice trayQuestionChoice) bool { return choice.Option != "allow" && choice.Option != "refuse" })
			for i := range choices {
				if choices[i].Option == "refuse" {
					choices[i].Label = "Not now"
				}
			}
			prompt.Choices, prompt.Default, prompt.Dismiss = choices, "refuse", "refuse"
			allow := form.Allow
			form.Allow = func(windowCtx context.Context, candidate []byte, amount int64) error {
				if allow == nil {
					clear(candidate)
					return errProviderConnectionChanged
				}
				limited, cancel := context.WithTimeout(windowCtx, 30*time.Second)
				stop := context.AfterFunc(ctx, cancel)
				defer stop()
				defer cancel()
				err := allow(limited, candidate, amount)
				if err == nil && providerPermission != nil && p.providerComplete != nil {
					err = p.providerComplete(limited, record, details.Permission)
				}
				if err == nil && providerPermission != nil {
					providerAnswered = providerPermission
				}
				providerFailure = err
				return err
			}
			if provider, ok := providerForPermission(details.Permission); ok {
				label, _ := hostedcatalogue.Lookup(provider)
				words := spendTitle(machineProgramTitler(ctx).promptName(details.Permission.Targets[0].Program), label.Label)
				prompt.Instruction = words
				if prompt.Permission != nil {
					card := *prompt.Permission
					card.Question, card.Instruction = words, words
					prompt.Permission = &card
				}
			}
			prompt.CredentialForm = form
			if surface, ok := p.surface.(interface{ CredentialFormSupported() bool }); !ok || !surface.CredentialFormSupported() {
				prompt.CredentialForm = nil
				prompt.Content += "\n\nConnection is not available on this native surface yet. Allow is disabled."
				if prompt.Permission != nil {
					card := *prompt.Permission
					card.Scope += "\n\nConnection is not available on this native surface yet. Allow is disabled."
					prompt.Permission = &card
				}
				prompt.Choices = slices.DeleteFunc(slices.Clone(prompt.Choices), func(choice trayQuestionChoice) bool { return choice.Option == "allow" })
			}
		}
	}
	if len(prompt.Choices) == 0 {
		return presentResult{Outcome: presentFailed, Err: errors.New("the question offers no answer")}
	}
	occurrence, err := questionOccurrence(record, prompt)
	if err != nil {
		return presentResult{Outcome: presentFailed, Err: err}
	}
	if p.shown != nil {
		p.shown(ctx, popupWindowRecord(record, details.Permission, prompt))
	}

	watchCtx, stopWatch := context.WithCancel(ctx)
	var watching sync.WaitGroup
	var staleWhileShown bool
	var staleMu sync.Mutex
	if watched {
		watching.Add(1)
		go func() {
			defer watching.Done()
			if p.watch(watchCtx, feed, record, details.Permission, retryMode, revision) {
				// The protected provider workflow rechecks service state after
				// its own permission commit and owns its final display outcome.
				if providerOwnGrant.Load() && !retryMode {
					return
				}
				staleMu.Lock()
				staleWhileShown = true
				staleMu.Unlock()
				p.surface.Dismiss()
			}
		}()
	}
	if err := ctx.Err(); err != nil {
		stopWatch()
		watching.Wait()
		return presentResult{Outcome: presentUnavailable, Err: err}
	}
	var commit *answerCommit
	if !providerQuestion && !retryMode && prompt.CredentialForm == nil {
		// The result names the app the question names: the permission's
		// program, else the bound program that asked (ASK-O11).
		requester := ""
		if details.Permission != nil && len(details.Permission.Targets) > 0 {
			requester = machineProgramTitler(ctx).promptName(details.Permission.Targets[0].Program)
		} else if asker.Program != "" {
			requester = machineProgramTitler(ctx).promptName(asker.Program)
		}
		commit = newAnswerCommit(p.resultWait(), p.resultHoldFor(), func(option string) (presentResult, string) {
			// The window's own answer ends the watch: the question answered
			// by this click must not close the window as answered elsewhere.
			stopWatch()
			watching.Wait()
			staleMu.Lock()
			stale := staleWhileShown
			staleMu.Unlock()
			result := p.commitQuestion(ctx, record, details.Permission, prompt, option, revision, stale)
			return result, answerResultSentence(requester, option, result)
		})
		occurrence = occurrence.withCommit(commit)
	}
	option, err := p.askPopup(ctx, occurrence)
	stopWatch()
	watching.Wait()
	if result, ok := commit.finish(); ok {
		return result
	}
	if providerAnswered != nil {
		return *providerAnswered
	}
	if providerPermission != nil {
		return presentResult{Outcome: presentUnavailable, Err: providerFailure, Provider: providerLabel(details.Permission)}
	}
	if providerRecorded != nil && providerFailure != nil {
		return presentResult{Outcome: presentUnavailable, Err: providerFailure, Provider: providerLabel(details.Permission)}
	}
	if retryMode {
		return presentResult{Outcome: presentClosed}
	}
	if p.session.Revision() != revision || !p.session.Unlocked() || errors.Is(err, errPromptNotShown) {
		return presentResult{Outcome: presentDeferred}
	}
	if err != nil {
		return presentResult{Outcome: presentFailed, Err: err}
	}
	if providerQuestion && option != "" && !slices.ContainsFunc(prompt.Choices, func(choice trayQuestionChoice) bool { return choice.Option == option }) {
		return presentResult{Outcome: presentStale, Stale: askclient.OperatorDecisionOutcomeInvalid}
	}
	if providerQuestion && option == "allow" {
		return presentResult{Outcome: presentStale, Stale: askclient.OperatorDecisionOutcomeForbidden}
	}
	staleMu.Lock()
	stale := staleWhileShown
	staleMu.Unlock()
	return p.commitQuestion(ctx, record, details.Permission, prompt, option, revision, stale)
}

// commitQuestion sends the person's option for a question shown as prompt,
// after the prompt's own checks: a Dismiss value is no answer, and a question
// that changed while shown is answered only by the person's own choice.
func (p *questionPresenter) commitQuestion(ctx context.Context, record askclient.RecordMetadata, permission *askclient.PermissionRequest,
	prompt trayQuestionPresentation, option string, revision uint64, stale bool) presentResult {
	if p.session.Revision() != revision || !p.session.Unlocked() {
		return presentResult{Outcome: presentDeferred}
	}
	if option == trayNotNow && prompt.Dismiss == trayNotNow && !slices.Contains(record.Options, option) {
		option = ""
	}
	// The watcher closes the prompt when the system withdraws, replaces or
	// answers the question elsewhere. That close returns the prompt's Dismiss
	// option, the same value Escape gives, so it is no choice of the person:
	// the prompt closes silently and nothing is sent (R23, 2026-11-10: an
	// install withdrew "Update connections" and its "not_now" was reported
	// as an answer that could not be sent).
	if stale && (option == "" || option == prompt.Dismiss) {
		return presentResult{Outcome: presentStale, Stale: askclient.OperatorDecisionOutcomeConflict, ClosedElsewhere: true}
	}
	if option == "" {
		return presentResult{Outcome: presentClosed}
	}
	if !slices.Contains(record.Options, option) {
		return presentResult{Outcome: presentStale, Stale: askclient.OperatorDecisionOutcomeInvalid}
	}
	result := p.answer(ctx, record, permission, option, revision)
	if permission != nil && len(permission.Targets) > 0 {
		result.Requester = machineProgramTitler(ctx).promptName(permission.Targets[0].Program)
	}
	// An answer that landed elsewhere after the re-read conflicts; the
	// question's own record names the option it recorded.
	if decision := result.Answered.Decision; result.Outcome == presentAnswered && decision.Outcome == askclient.OperatorDecisionOutcomeConflict && decision.Record == nil {
		_, current := p.readShownQuestion(ctx, record)
		result.Recorded = current.Recorded
	}
	if record.Key == asks.ProgramReviewKey && option == "repair" && result.Outcome == presentAnswered &&
		result.Answered.Decision.Outcome == askclient.OperatorDecisionOutcomeAnswered && result.Answered.Decision.Record != nil &&
		result.Answered.Decision.Record.ID == record.ID && result.Answered.Decision.Record.Option == "repair" {
		open := p.programRepair
		if open == nil {
			open = launchProgramRepairPanel
		}
		if err := open(); err != nil {
			result.Err = err
		}
	}
	return result
}

func (p *questionPresenter) recheckProviderAnswer(ctx context.Context, shown askclient.RecordMetadata, permission *askclient.PermissionRequest, revision uint64) error {
	if p.session.Revision() != revision || !p.session.Unlocked() {
		return errProviderConnectionChanged
	}
	operator, err := p.operator(ctx)
	if err != nil {
		return errProviderConnectionChanged
	}
	content, err := readQuestionContent(ctx, operator, p.account, shown.ID)
	read := content.Question.Details.Question
	if err != nil || read.Question.Outcome != askclient.OperatorQuestionOutcomeFound || read.Question.Record == nil || read.Question.Record.Option != "allow" || !sameQuestionContent(shown, *read.Question.Record) || !samePermissionTargets(permission, content.Question.Details.Permission) || read.Question.AnsweredBy != nil && *read.Question.AnsweredBy == askclient.AnswererResponder {
		return errProviderConnectionChanged
	}
	return nil
}

func (p *questionPresenter) readProviderRetryQuestion(ctx context.Context, shown askclient.RecordMetadata) (askclient.QuestionContent, presentResult) {
	operator, err := p.operator(ctx)
	if err != nil {
		return askclient.QuestionContent{}, presentResult{Outcome: presentUnavailable, Err: err}
	}
	content, err := readQuestionContent(ctx, operator, p.account, shown.ID)
	read := content.Question.Details.Question.Question
	if err != nil || read.Outcome == askclient.OperatorQuestionOutcomeUnavailable {
		return askclient.QuestionContent{}, presentResult{Outcome: presentUnavailable, Err: errProviderConnectionChanged}
	}
	if read.Outcome != askclient.OperatorQuestionOutcomeFound || read.Record == nil || read.Record.Key != asks.FirstUseKey || read.Record.Option != "allow" || !sameQuestionContent(shown, *read.Record) || !providerPairPermission(content.Question.Details.Permission) || read.AnsweredBy != nil && *read.AnsweredBy == askclient.AnswererResponder {
		return askclient.QuestionContent{}, presentResult{Outcome: presentStale, Stale: askclient.OperatorDecisionOutcomeConflict, ClosedElsewhere: true, Err: errProviderConnectionChanged}
	}
	permission := *content.Question.Details.Permission
	permission.Targets = slices.Clone(permission.Targets)
	content.Question.Details.Permission = &permission
	return content, presentResult{Outcome: presentAnswered}
}

func (p *questionPresenter) reopenProvider(ctx context.Context, id string) presentResult {
	operator, err := p.operator(ctx)
	if err != nil {
		return presentResult{Outcome: presentUnavailable, Err: err}
	}
	content, err := readQuestionContent(ctx, operator, p.account, id)
	read := content.Question.Details.Question.Question
	if err != nil || read.Outcome != askclient.OperatorQuestionOutcomeFound || read.Record == nil {
		return presentResult{Outcome: presentUnavailable, Err: errProviderConnectionChanged}
	}
	return p.presentProviderMode(ctx, *read.Record, true)
}

func (p *questionPresenter) retryProviderAllow(ctx context.Context, shown askclient.RecordMetadata, permission *askclient.PermissionRequest, revision uint64) presentResult {
	if err := p.recheckProviderAnswer(ctx, shown, permission, revision); err != nil {
		return presentResult{Outcome: presentUnavailable, Err: err}
	}
	operator, err := p.operator(ctx)
	if err != nil {
		return presentResult{Outcome: presentUnavailable, Err: err}
	}
	var rules grants.RuleOperator = questionRules()
	if p.rules != nil {
		rules = p.rules()
	}
	answered, err := grants.RetryFirstUseRule(ctx, operator, rules, p.account, shown.ID)
	return presentResult{Outcome: presentAnswered, Answered: answered, Err: err}
}

// readShownQuestion freezes the service-authored permission targets and recorded
// publisher before display. The client chooses legacy prose only when an old
// service explicitly refuses the details method. Unavailable or malformed
// current details never become an inferred permission request.
//
// It also reads the bound program that asked (asks ASK-O11), absent from an
// older service, so the prompt names the asker by the program it keeps.
func (p *questionPresenter) readShownQuestion(ctx context.Context, record askclient.RecordMetadata) (askclient.QuestionContent, presentResult) {
	ctx, cancel := context.WithTimeout(ctx, p.callBudget())
	defer cancel()
	operator, err := p.operator(ctx)
	if err != nil {
		return askclient.QuestionContent{}, presentResult{Outcome: presentUnavailable, Stale: askclient.OperatorDecisionOutcomeUnavailable, Err: err}
	}
	content, err := readQuestionContent(ctx, operator, p.account, record.ID)
	asker := &content.Question
	read := asker.Details.Question.Question
	switch {
	case err != nil:
		return askclient.QuestionContent{}, presentResult{Outcome: presentUnavailable, Stale: askclient.OperatorDecisionOutcomeUnavailable, Err: err}
	case read.Outcome == askclient.OperatorQuestionOutcomeUnknown:
		return askclient.QuestionContent{}, presentResult{Outcome: presentStale, Stale: askclient.OperatorDecisionOutcomeUnknown, ClosedElsewhere: true}
	case read.Outcome != askclient.OperatorQuestionOutcomeFound || read.Record == nil:
		return askclient.QuestionContent{}, presentResult{Outcome: presentUnavailable, Stale: askclient.OperatorDecisionOutcomeUnavailable}
	case read.Record.Option != "" || !sameQuestionContent(record, *read.Record):
		return askclient.QuestionContent{}, presentResult{Outcome: presentStale, Stale: askclient.OperatorDecisionOutcomeConflict, ClosedElsewhere: true, Recorded: read.Record.Option}
	}
	if asker.Details.Permission != nil {
		permission := *asker.Details.Permission
		permission.Targets = slices.Clone(permission.Targets)
		asker.Details.Permission = &permission
	}
	if content.Content != nil {
		retained := *content.Content
		retained.Slots = maps.Clone(retained.Slots)
		content.Content = &retained
	}
	return content, presentResult{Outcome: presentAnswered}
}

// answer re-reads the question and sends option only when the question is
// still pending with the content the person saw (ASK-O6).
func (p *questionPresenter) answer(ctx context.Context, shown askclient.RecordMetadata, permission *askclient.PermissionRequest, option string, revision uint64, recordProviderOnly ...bool) presentResult {
	ctx, cancel := context.WithTimeout(ctx, p.callBudget())
	defer cancel()
	operator, err := p.operator(ctx)
	if err != nil {
		return presentResult{Outcome: presentUnavailable, Stale: askclient.OperatorDecisionOutcomeUnavailable, Err: err}
	}
	current, err := listPresenterQuestions(ctx, operator)
	if err != nil {
		return presentResult{Outcome: presentUnavailable, Stale: askclient.OperatorDecisionOutcomeUnavailable, Err: err}
	}
	if outcome, ok := revalidateQuestion(shown, current); !ok {
		return presentResult{Outcome: presentStale, Stale: outcome, Recorded: recordedOption(shown.ID, current)}
	}
	content, checked := p.readShownQuestion(ctx, shown)
	if checked.Outcome != presentAnswered {
		checked.ClosedElsewhere = false
		return checked
	}
	if !samePermissionTargets(permission, content.Question.Details.Permission) {
		return presentResult{Outcome: presentStale, Stale: askclient.OperatorDecisionOutcomeConflict}
	}
	if p.session.Revision() != revision || !p.session.Unlocked() {
		return presentResult{Outcome: presentDeferred}
	}
	var rules grants.RuleOperator = questionRules()
	if p.rules != nil {
		rules = p.rules()
	}
	// grants answers only while the question is pending (ASK-O8): an answer
	// that landed elsewhere after the re-read is conflict and writes no rule.
	var answered grants.Answered
	if len(recordProviderOnly) > 0 && recordProviderOnly[0] && providerPairPermission(permission) && option == "allow" {
		var leased bool
		leased, err = beginPopupProviderCompletion(ctx, shown.ID)
		if !leased {
			answered.Decision, err = operator.AnswerQuestionIfPendingContext(ctx, shown.ID, option)
		} else if err == nil {
			shown.Option, shown.Yes = option, true
			answered.Decision = askclient.OperatorDecision{Outcome: askclient.OperatorDecisionOutcomeAnswered, Record: &shown}
		}
	} else {
		answered, err = grants.AnswerQuestion(ctx, operator, rules, p.account, shown.ID, option)
	}
	if err == nil {
		p.afterAnswer(answered.Decision)
		if answered.Decision.Outcome == askclient.OperatorDecisionOutcomeAnswered && answered.Decision.Record != nil && answered.Decision.Record.ID == shown.ID {
			read := content.Question.Details.Question.Question
			if body, ok := unsignedAnswerNotice(shown, publisherOfRead(read), content.Content, option); ok {
				notice := p.notice
				if notice == nil {
					notice = postAnswerNotice
				}
				if noticeErr := notice(ctx, trayDisplayName, body); noticeErr != nil {
					log.Printf("answer notice: %v", noticeErr)
				}
			}
		}
	}
	return presentResult{Outcome: presentAnswered, Answered: answered, Err: err}
}

// afterAnswer raises the platform's administrator prompt for the installed
// helper right after the person's once on a system-access question, and for
// nothing else (asks ASK-S1, facade FAC-H3).
func (p *questionPresenter) afterAnswer(decision askclient.OperatorDecision) {
	record := decision.Record
	if decision.Outcome != askclient.OperatorDecisionOutcomeAnswered || record == nil || record.Key != asks.SystemSecurityLogKey || record.Option != "once" {
		return
	}
	launch := p.launch
	if launch == nil {
		launch = launchSystemAccess
	}
	var owner uintptr
	if surface, ok := p.surface.(interface{ OwnerWindow() uintptr }); ok {
		owner = surface.OwnerWindow()
	}
	launch(owner, protected.OperationSecurityLogPage, record.ID)
}

// questionFeed reads operator@1's change feed position for a prompt about
// to read the occurrence it shows. ok is false when the operator offers no
// feed.
func (p *questionPresenter) questionFeed(ctx context.Context) (occurrenceFeed, bool) {
	if p.operator == nil {
		return occurrenceFeed{}, false
	}
	read, cancel := context.WithTimeout(ctx, p.callBudget())
	operator, err := p.operator(read)
	cancel()
	if err != nil {
		return occurrenceFeed{}, false
	}
	return startOccurrenceFeed(ctx, observerOf(operator), p.callBudget())
}

// watch re-reads the question on each change to it and each session change,
// until ctx ends, and reports true once it is no longer pending as shown. A
// read that fails keeps the prompt open; the answer path re-reads again
// before sending.
func (p *questionPresenter) watch(ctx context.Context, feed occurrenceFeed, shown askclient.RecordMetadata, permission *askclient.PermissionRequest, retryProvider bool, revision uint64) bool {
	for feed.next(ctx, shown.ID, p.session) {
		if !p.session.Unlocked() || p.session.Revision() != revision {
			return true
		}
		var content askclient.QuestionContent
		var checked presentResult
		if retryProvider {
			content, checked = p.readProviderRetryQuestion(ctx, shown)
		} else {
			content, checked = p.readShownQuestion(ctx, shown)
		}
		if ctx.Err() != nil {
			return false
		}
		if retryProvider && checked.Outcome == presentUnavailable {
			return true
		}
		if checked.Outcome == presentUnavailable {
			continue
		}
		if checked.Outcome != presentAnswered || !samePermissionTargets(permission, content.Question.Details.Permission) {
			return true
		}
	}
	return false
}

func samePermissionTargets(a, b *askclient.PermissionRequest) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return slices.Equal(a.Targets, b.Targets)
}

func (p *questionPresenter) callBudget() time.Duration {
	if p.budget > 0 {
		return p.budget
	}
	return trayAnswerBudget
}

// listPresenterQuestions reads every page of the current book through the
// asks client's ListAllQuestionsContext: one gap restart (ASK-O2), and a
// stalled cursor or any other refusal is unavailable.
func listPresenterQuestions(ctx context.Context, operator presenterOperator) ([]askclient.RecordMetadata, error) {
	return presenterList(operator.ListAllQuestionsContext(ctx))
}

// presenterList turns the client's list refusal into the presenter refusal.
func presenterList[R any](records []R, err error) ([]R, error) {
	var refusal *askclient.PageRefusal
	if errors.As(err, &refusal) {
		return nil, &presenterRefusal{outcome: refusal.Outcome}
	}
	return records, err
}

type presenterRefusal struct{ outcome string }

func (r *presenterRefusal) Error() string { return "question list refused: " + r.outcome }

// revalidateQuestion compares the question as shown with the current book.
// ok is true only when it is still pending with identical content. Otherwise
// the outcome is the operator's own word for the case: unknown for a question
// no longer retained, conflict for one answered elsewhere or changed.
func revalidateQuestion(shown askclient.RecordMetadata, current []askclient.RecordMetadata) (askclient.OperatorDecisionOutcome, bool) {
	for _, record := range current {
		if record.ID != shown.ID {
			continue
		}
		if record.Option != "" || !sameQuestionContent(shown, record) {
			return askclient.OperatorDecisionOutcomeConflict, false
		}
		return askclient.OperatorDecisionOutcomeAnswered, true
	}
	return askclient.OperatorDecisionOutcomeUnknown, false
}

// recordedOption is the option the current book records for id, or empty.
func recordedOption(id string, current []askclient.RecordMetadata) string {
	for _, record := range current {
		if record.ID == id {
			return record.Option
		}
	}
	return ""
}

func sameQuestionContent(a, b askclient.RecordMetadata) bool {
	return a.ID == b.ID && a.Asker == b.Asker && a.Key == b.Key && a.About == b.About &&
		a.Text == b.Text && a.Asked == b.Asked && slices.Equal(a.Options, b.Options)
}

// presentFresh presents newly pending questions one at a time and applies
// each report. A deferred question and every question after it are left
// unseen, so a poll after unlock presents them again. OpenQuestions opens
// the Questions page in the Panel window. presentFresh returns false when ctx
// ended.
func presentFresh(ctx context.Context, fresh []askclient.RecordMetadata, present func(context.Context, askclient.RecordMetadata) presentResult,
	announcer *trayAnnouncer, openQuestions func()) bool {
	for i, record := range fresh {
		result := present(ctx, record)
		if ctx.Err() != nil {
			return false
		}
		if result.Err != nil {
			log.Printf("native question prompt: %v", result.Err)
		}
		report := presenterResultReport(result)
		if report.Requeue {
			for _, rest := range fresh[i:] {
				announcer.forget(rest.ID)
			}
			return true
		}
		if report.OpenQuestions {
			openQuestions()
		}
		if report.Notice != nil {
			if err := postPresenterNotice(ctx, *report.Notice); err != nil {
				log.Printf("presenter notice: %v", err)
			}
		}
		if result.savePending() {
			followPendingSave(ctx, result, postPresenterNotice)
		}
	}
	return true
}

// presenterReport is what follows a prompt: the Questions page in the Panel
// window when OpenQuestions is set, or one OS notification. The native
// question style shows Book occurrences only and never a report.
type presenterReport struct {
	OpenQuestions bool
	// Requeue means the question should be presented again later.
	Requeue bool
	// Notice is the one OS notification posted in place of a popup.
	Notice *presenterNotice
}

// presenterResultReport reports failed or uncertain completion. A successful
// answer finishes at the question dialog; the requesting application retries
// its action after the answer.
func presenterResultReport(result presentResult) presenterReport {
	if result.ShownInWindow {
		// The Ask window showed the result sentence before it closed
		// (ASK-INWINDOW-RESULT): no notice or page repeats it. An answer
		// that could not be confirmed still opens the Questions page.
		if result.Outcome == presentUnavailable || result.Outcome == presentFailed {
			return presenterReport{OpenQuestions: true}
		}
		return presenterReport{}
	}
	switch result.Outcome {
	case presentDeferred:
		return presenterReport{Requeue: true}
	case presentClosed, presentPermissions:
		return presenterReport{}
	case presentFailed:
		return presenterReport{OpenQuestions: true}
	case presentStale:
		if result.ClosedElsewhere || result.Recorded != "" {
			// Already answered elsewhere: the window closed with nothing
			// left to report.
			return presenterReport{}
		}
		// No answer was sent; the Questions page shows the question as it
		// now is.
		return presenterReport{OpenQuestions: true}
	case presentUnavailable:
		if errors.Is(result.Err, errProviderPermissionRemoved) {
			// An Activity line, never a popup (architect popup ruling
			// 2026-11-10, row 28).
			return presenterReport{}
		}
		var native interface{ NativeCredentialMessage() string }
		if errors.As(result.Err, &native) {
			// Setup the person started didn't finish: one notification
			// that opens Setup (row 28).
			title := "Couldn't connect"
			if result.Provider != "" {
				title = result.Provider + " not connected"
			}
			return presenterReport{Notice: &presenterNotice{Title: title, Body: native.NativeCredentialMessage(), Action: noticeOpenSetup}}
		}
		// No answer was sent; the Questions page shows the service state.
		return presenterReport{OpenQuestions: true}
	}
	// Architect popup ruling 2026-11-10, rows 29 to 32: a confirmation, an
	// echo of the answer and a changed question close silently; the
	// Questions page shows the current state. A permission the person
	// allowed that was not saved is one notification: the app asks again.
	if notice, ok := permissionNotSavedReport(result); ok {
		return notice
	}
	answered := result.Answered
	if result.Err == nil && answered.RuleOutcome == grants.RuleCompleted {
		return presenterReport{}
	}
	unconfirmedEffect := result.Err != nil
	if typed := result.TypedAnswered; typed != nil {
		answered.Decision = typed.Decision
		unconfirmedEffect = typedPermissionEffectUnconfirmed(*typed, result.Err)
		if typed.RuleOutcome != "" || typed.Effect != nil && (typed.Edit == nil || typed.Edit.Outcome != rightsclient.PolicyEditOutcomeApplied) {
			answered.RuleOutcome = "not_written"
		}
	}
	decision := answered.Decision
	if decision.Outcome != askclient.OperatorDecisionOutcomeAnswered || decision.Record == nil {
		return presenterReport{}
	}
	notWritten := result.Err != nil || answered.RuleOutcome != "" || answered.Rule != nil && (answered.Edit == nil || answered.Edit.Outcome != rightsclient.PolicyEditOutcomeApplied)
	unconfirmed := unconfirmedEffect || answered.RuleOutcome == "unavailable" || answered.Edit != nil && answered.Edit.Outcome == rightsclient.PolicyEditOutcomeUnavailable
	if notWritten && !unconfirmed && (decision.Record.Yes || decision.Record.Option == "allow" || decision.Record.Option == "never") {
		return permissionUnwrittenNotice(result)
	}
	return presenterReport{}
}

// savePending reports an Allow whose save outlived the answer call.
func (r presentResult) savePending() bool {
	return r.TypedAnswered != nil && r.TypedAnswered.Later != nil
}

// followPendingSave waits for an Allow's save that outlived its answer call
// and posts the one notice its own outcome gives: "Couldn't save that
// permission" when it ended unsaved, nothing when it saved. The returned
// channel closes when the wait ends.
func followPendingSave(ctx context.Context, result presentResult, post func(context.Context, presenterNotice) error) <-chan struct{} {
	ended := make(chan struct{})
	if !result.savePending() {
		close(ended)
		return ended
	}
	later := result.TypedAnswered.Later
	go func() {
		defer close(ended)
		select {
		case end := <-later:
			if notice := pendingSaveNotice(end, result.Requester); notice != nil {
				if err := post(ctx, *notice); err != nil {
					log.Printf("presenter notice: %v", err)
				}
			}
		case <-ctx.Done():
		}
	}()
	return ended
}

// pendingSaveNotice is the one notice of an Allow's save that ended after
// its caller left: none when it saved, else the report of its outcome, and
// the unwritten-permission notice when that report names none.
func pendingSaveNotice(end grants.PermissionSaveEnd, requester string) *presenterNotice {
	answered := end.Answered
	if end.Err == nil && answered.Edit != nil && answered.Edit.Outcome == rightsclient.PolicyEditOutcomeApplied {
		return nil
	}
	ended := presentResult{Outcome: presentAnswered, TypedAnswered: &answered, Err: end.Err, Requester: requester}
	if report := presenterResultReport(ended); report.Notice != nil {
		return report.Notice
	}
	return permissionUnwrittenNotice(ended).Notice
}

// permissionNotSavedReport is the one notice after an Allow whose permission
// its owner could not save and released: the app asks again.
func permissionNotSavedReport(result presentResult) (presenterReport, bool) {
	notSaved := result.Answered.NotSaved
	if typed := result.TypedAnswered; typed != nil {
		notSaved = typed.NotSaved
	}
	if !notSaved {
		return presenterReport{}, false
	}
	return permissionNotSavedNotice(result.Requester), true
}

// permissionUnwrittenNotice reports a recorded answer whose permission was not
// saved and which nothing released: the app does not ask again, and the person
// finishes it on the Questions page.
func permissionUnwrittenNotice(result presentResult) presenterReport {
	// offered is the Questions page's control that saves the answer.
	body, offered := "Choose Retry saving permission on the Questions page.", "Retry"
	rule := result.Answered.Rule
	if result.TypedAnswered != nil {
		body, offered = "Review it on the Questions page.", ""
	} else if rule != nil && rule.Action == "abstraction.credentials/apply" {
		body, offered = "Finish setup on the Questions page.", "Finish setup"
		if !rule.Permit {
			body, offered = "Review it on the Questions page.", ""
		}
	}
	if result.TypedAnswered == nil && result.Answered.RuleOutcome == grants.RuleChanged {
		body = "A newer setting was kept."
		if offered != "" {
			body += " " + offered + " on the Questions page replaces it."
		}
	}
	return presenterReport{Notice: &presenterNotice{Title: grants.PermissionNotSavedTitle, Body: body}}
}

// permissionNotSavedNotice is "Couldn't save that permission" / "<App> will
// ask again." as one OS notification (architect popup ruling 2026-11-10,
// rows 31 and 32).
func permissionNotSavedNotice(app string) presenterReport {
	if app == "" {
		app = "The app"
	}
	return presenterReport{Notice: &presenterNotice{Title: grants.PermissionNotSavedTitle, Body: grants.PermissionNotSavedBody(app)}}
}

// popupWindowMessage names the record of a question window's words. The
// runtime's asks.popup.shown record names the question; this one carries
// what the window says, as the person reads it.
const popupWindowMessage = "asks.popup.window"

// popupWindowRecord is the log record of the window shown for record: its
// title, heading, body and buttons. Details stay out; a credential's shape
// in any shown text is redacted.
func popupWindowRecord(record askclient.RecordMetadata, permission *askclient.PermissionRequest, prompt trayQuestionPresentation) map[string]string {
	buttons := make([]string, 0, len(prompt.Choices))
	for _, choice := range prompt.Choices {
		buttons = append(buttons, choice.Label)
	}
	attrs := map[string]string{
		"question.id":   record.ID,
		"question.key":  record.Key,
		"popup.title":   redact.Values(prompt.Title),
		"popup.heading": redact.Values(prompt.Instruction),
		"popup.body":    redact.Values(prompt.Content),
		"popup.buttons": strings.Join(buttons, ", "),
	}
	if permission != nil && len(permission.Targets) > 0 {
		attrs["caller.program"] = permission.Targets[0].Program
	}
	return attrs
}
