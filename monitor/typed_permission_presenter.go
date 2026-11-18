package main

import (
	asksapi "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"

	"context"
	"errors"
	"reflect"
	"slices"
	"sync"

	asks "github.com/openabstractions/abstraction-asks/go"
	askclient "github.com/openabstractions/abstraction-asks/go/client"
	facade "github.com/openabstractions/abstraction-facade/go"
	"github.com/openabstractions/abstraction-facade/go/grants"
	rightsclient "github.com/openabstractions/abstraction-rights/go/client"
)

const asksTypedPermissionKey = asks.TypedPermissionKey

func typedPermissionEffectUnconfirmed(answered grants.PermissionAnswered, err error) bool {
	return err != nil || answered.RuleOutcome == "unavailable" ||
		answered.Edit != nil && answered.Edit.Outcome == rightsclient.PolicyEditOutcomeUnavailable
}

type presenterPermissionOperator interface {
	ReadPermissionDetailsContext(context.Context, string) (asksapi.TypedPermissionDetails, error)
	ListPermissionsContext(context.Context, string, int64) (askclient.OperatorPage, error)
	ListAllPermissionsContext(context.Context) ([]askclient.RecordMetadata, error)
	AnswerPermissionIfPendingContext(context.Context, string, string) (askclient.OperatorDecision, error)
}

func defaultPresenterPermissions(ctx context.Context) (presenterPermissionOperator, error) {
	return panelMachine().ResolveAsksPermissionOperator(ctx, facade.Requirements{Scope: facade.ScopeLocal})
}

func (p *questionPresenter) permissionOperator(ctx context.Context) (presenterPermissionOperator, error) {
	if p.permissions != nil {
		return p.permissions(ctx)
	}
	return defaultPresenterPermissions(ctx)
}

// Resolve the rule owner only if the recorded answer needs an effect. A refusal
// remains an Asks decision, and carries no caller-built Rights selector.
type panelPermissionRules struct{ operator grants.PermissionRuleOperator }

func (r *panelPermissionRules) resolve(ctx context.Context) (grants.PermissionRuleOperator, error) {
	if r.operator == nil {
		operator, err := panelMachine().ResolveRightsOperatorV2(ctx, facade.Requirements{Scope: facade.ScopeLocal})
		if err != nil {
			return nil, err
		}
		r.operator = operator
	}
	return r.operator, nil
}

func (r *panelPermissionRules) ListSelectorRulesContext(ctx context.Context, cursor string, limit int64) (rightsclient.SelectorRulePage, error) {
	operator, err := r.resolve(ctx)
	if err != nil {
		return rightsclient.SelectorRulePage{}, err
	}
	return operator.ListSelectorRulesContext(ctx, cursor, limit)
}

func (r *panelPermissionRules) ApplyPermissionAllowContext(ctx context.Context, expected, id string) (rightsclient.SelectorEdit, error) {
	operator, err := r.resolve(ctx)
	if err != nil {
		return rightsclient.SelectorEdit{}, err
	}
	return operator.ApplyPermissionAllowContext(ctx, expected, id)
}

func (r *panelPermissionRules) UndoPermissionEffectContext(ctx context.Context, expected, id string) (rightsclient.SelectorEdit, error) {
	operator, err := r.resolve(ctx)
	if err != nil {
		return rightsclient.SelectorEdit{}, err
	}
	undo, ok := operator.(interface {
		UndoPermissionEffectContext(context.Context, string, string) (rightsclient.SelectorEdit, error)
	})
	if !ok {
		return rightsclient.SelectorEdit{}, errors.New("rights: permission Undo unavailable")
	}
	return undo.UndoPermissionEffectContext(ctx, expected, id)
}

// The strict public reader validates the full effect, digest, display alignment
// and receiving account. This route never attempts a legacy question method.
func (p *questionPresenter) readShownPermission(ctx context.Context, shown askclient.RecordMetadata) (asksapi.TypedPermissionDetails, presentResult) {
	ctx, cancel := context.WithTimeout(ctx, p.callBudget())
	defer cancel()
	operator, err := p.permissionOperator(ctx)
	if err != nil {
		return asksapi.TypedPermissionDetails{}, presentResult{Outcome: presentUnavailable, Err: err}
	}
	details, err := readTypedPermissionDetails(ctx, operator, p.account, shown.ID)
	read := details.Question.Question
	if err != nil {
		return asksapi.TypedPermissionDetails{}, presentResult{Outcome: presentUnavailable, Err: err}
	}
	if read.Outcome == askclient.OperatorQuestionOutcomeUnknown {
		return asksapi.TypedPermissionDetails{}, presentResult{Outcome: presentStale, Stale: askclient.OperatorDecisionOutcomeUnknown, ClosedElsewhere: true}
	}
	if read.Outcome != askclient.OperatorQuestionOutcomeFound || read.Record == nil {
		return asksapi.TypedPermissionDetails{}, presentResult{Outcome: presentUnavailable}
	}
	if read.Record.Option != "" || !sameQuestionContent(shown, *read.Record) {
		return asksapi.TypedPermissionDetails{}, presentResult{Outcome: presentStale, Stale: askclient.OperatorDecisionOutcomeConflict, ClosedElsewhere: true, Recorded: read.Record.Option}
	}
	return details, presentResult{Outcome: presentAnswered}
}

func (p *questionPresenter) presentPermission(ctx context.Context, record askclient.RecordMetadata) presentResult {
	record.Options = slices.Clone(record.Options)
	if !p.session.Unlocked() {
		return presentResult{Outcome: presentDeferred}
	}
	revision := p.session.Revision()
	feed, watched := p.questionFeed(ctx)
	shown, checked := p.readShownPermission(ctx, record)
	if checked.Outcome != presentAnswered {
		return checked
	}
	if p.session.Revision() != revision || !p.session.Unlocked() {
		return presentResult{Outcome: presentDeferred}
	}
	names := machineProgramTitler(ctx)
	prompt := trayTypedPermissionView(record, shown, names)
	if len(prompt.Choices) == 0 {
		return presentResult{Outcome: presentFailed, Err: errors.New("the typed permission cannot be presented")}
	}
	occurrence, err := questionOccurrence(record, prompt)
	if err != nil {
		return presentResult{Outcome: presentFailed, Err: err}
	}
	answered := newAnsweredDelivery()
	occurrence = occurrence.withAnswered(answered)
	watchCtx, stopWatch := context.WithCancel(ctx)
	var watching sync.WaitGroup
	var mu sync.Mutex
	stale := false
	if watched {
		watching.Add(1)
		go func() {
			defer watching.Done()
			if p.watchPermission(watchCtx, feed, record, shown) {
				mu.Lock()
				stale = true
				mu.Unlock()
				if p.session.Revision() == revision && p.session.Unlocked() {
					undoable := false
					if shown.Effect != nil {
						targets, _, app := grants.ApplicationPermissionRules(*shown.Effect)
						undoable = app && grants.FirstUseTier(targets[0].Action, targets[0].Resource, grants.TierFacts{}).Answerable()
					}
					if view, ok := p.answeredStateFor(watchCtx, record, prompt, undoable); ok && answered.deliver(view) {
						return
					}
				}
				p.surface.Dismiss()
			}
		}()
	}
	// The window closes on the click; the answer and its save run on.
	commit := newAnswerCommit(func(option string) presentResult {
		// This click's own answer must not read as one given elsewhere. The
		// answer re-reads the question and refuses any change while shown.
		stopWatch()
		watching.Wait()
		// The answer outlives the window, its lease and the presentation:
		// only the end of the process ends it.
		return p.commitPermission(context.WithoutCancel(ctx), record, shown, option, revision, names)
	})
	occurrence = occurrence.withCommit(commit)
	option, err := p.askPopup(ctx, occurrence)
	stopWatch()
	watching.Wait()
	if result, ok := commit.finish(); ok {
		return result
	}
	if p.session.Revision() != revision || !p.session.Unlocked() || errors.Is(err, errPromptNotShown) {
		return presentResult{Outcome: presentDeferred}
	}
	if err != nil {
		return presentResult{Outcome: presentFailed, Err: err}
	}
	mu.Lock()
	interrupted := stale
	mu.Unlock()
	if interrupted {
		return presentResult{Outcome: presentStale, Stale: askclient.OperatorDecisionOutcomeConflict, ClosedElsewhere: true}
	}
	if option == "" {
		return presentResult{Outcome: presentClosed}
	}
	return p.commitPermission(ctx, record, shown, option, revision, names)
}

// commitPermission sends the person's option for the typed permission shown.
func (p *questionPresenter) commitPermission(ctx context.Context, record askclient.RecordMetadata, shown asksapi.TypedPermissionDetails, option string, revision uint64, names *programTitler) presentResult {
	requester := permissionRequesterTitle(names, shown)
	if !slices.Contains(record.Options, option) {
		return presentResult{Outcome: presentStale, Stale: askclient.OperatorDecisionOutcomeInvalid, Requester: requester}
	}
	result := p.answerPermission(ctx, record, shown, option, revision)
	result.Requester = requester
	// An answer that landed elsewhere after the re-read conflicts; the
	// question's own record names the option it recorded.
	if typed := result.TypedAnswered; typed != nil && typed.Decision.Outcome == askclient.OperatorDecisionOutcomeConflict && typed.Decision.Record == nil {
		_, current := p.readShownPermission(ctx, record)
		result.Recorded = current.Recorded
	}
	return result
}

// permissionRequesterTitle is the asking app's title: a message question's
// sender, else the effect's subject program.
func permissionRequesterTitle(names *programTitler, shown asksapi.TypedPermissionDetails) string {
	if shown.Effect == nil {
		return ""
	}
	if _, captured, ok := grants.AgentMessageLegacyEffect(*shown.Effect); ok {
		sender, _ := messagePermissionTitles(names, captured)
		return sender
	}
	return names.promptName(shown.Effect.Subject.Program)
}

// messagePermissionAnsweredSentence is what the person's click did to a
// message question, in its own titles; "" for any other permission.
func messagePermissionAnsweredSentence(names *programTitler, shown asksapi.TypedPermissionDetails, option string) string {
	if shown.Effect == nil {
		return ""
	}
	_, captured, ok := grants.AgentMessageLegacyEffect(*shown.Effect)
	if !ok {
		return ""
	}
	sender, receivers := messagePermissionTitles(names, captured)
	return grants.MessagePermissionAnswered(sender, receivers, option == "allow")
}

// answerPermission sends the person's option for the typed permission shown
// and saves an Allow, without a time limit of the presenter's. It ends when
// the answer and its save are on record, when the runtime refuses them, or
// when the question no longer exists. A failed call waits for the runtime
// and reads the question again: an answer whose reply was lost but which
// the runtime recorded goes on to its save.
func (p *questionPresenter) answerPermission(ctx context.Context, record askclient.RecordMetadata, shown asksapi.TypedPermissionDetails, option string, revision uint64) presentResult {
	var rules grants.PermissionRuleOperator = &panelPermissionRules{}
	if p.permissionRules != nil {
		rules = p.permissionRules()
	}
	return permissionAnswer{
		operator: p.permissionOperator, rules: rules, account: p.account, id: record.ID, option: option, session: p.session,
		pending: func(current asksapi.TypedPermissionDetails) bool {
			return sameQuestionContent(record, *current.Question.Question.Record) && reflect.DeepEqual(shown, current)
		},
		same: func(current asksapi.TypedPermissionDetails) bool {
			return sameQuestionContent(record, *current.Question.Question.Record) && samePermissionEffect(shown, current)
		},
		deferred: func() bool { return p.session.Revision() != revision || !p.session.Unlocked() },
	}.settle(ctx)
}

// samePermissionEffect reports that two reads of a typed permission carry the
// same effect and display, whatever their question's answer state.
func samePermissionEffect(a, b asksapi.TypedPermissionDetails) bool {
	a.Question, b.Question = askclient.AttributedQuestion{}, askclient.AttributedQuestion{}
	return reflect.DeepEqual(a, b)
}

// watchPermission re-reads the typed permission on each change to it until
// ctx ends, and reports true once it changed in any way from the one shown.
func (p *questionPresenter) watchPermission(ctx context.Context, feed occurrenceFeed, record askclient.RecordMetadata, shown asksapi.TypedPermissionDetails) bool {
	for feed.next(ctx, record.ID, p.session) {
		current, checked := p.readShownPermission(ctx, record)
		if ctx.Err() != nil || checked.Outcome == presentUnavailable {
			continue
		}
		if checked.Outcome != presentAnswered || !reflect.DeepEqual(shown, current) {
			return true
		}
	}
	return false
}
