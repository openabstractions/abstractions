package main

import (
	asksapi "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"

	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"syscall"
	"time"

	askclient "github.com/openabstractions/abstraction-asks/go/client"
	"github.com/openabstractions/abstraction-facade/go/grants"
)

// answerUntilSettled sends the person's answer to a question and writes its
// rule, without a time limit of the presenter's. It ends when the answer and
// its rule are on record, when the runtime refuses them, or when the question
// no longer exists. A call that fails, as when the runtime is busy or
// restarts, waits for the runtime and reads the question again: an answer
// whose reply was lost but which the runtime recorded goes on to its rule.
func (p *questionPresenter) answerUntilSettled(ctx context.Context, shown askclient.RecordMetadata, permission *askclient.PermissionRequest, option string, revision uint64) presentResult {
	started := time.Now()
	sent := false
	result := retryAnswerCall(ctx, p.session, shown.ID, func() (presentResult, bool, error) {
		result := p.answer(ctx, shown, permission, option, revision)
		if sent && result.Outcome == presentStale && result.Recorded == option {
			result = p.retryRecordedRule(ctx, shown.ID)
		}
		sent = sent || result.Outcome == presentAnswered
		return result, answerRetries(ctx, result), result.Err
	})
	logAnswerEnd(shown.ID, option, started, result)
	return result
}

// retryAnswerCall runs attempt until it reports an end, waiting for the
// runtime or a session change between attempts. The wait grows from
// runtimeRetry to runtimeRetryLimit; a session change ends it at once. Each
// attempt reads the question again before it answers, so an answer is never
// sent to a question that changed. It gives up only when ctx ends.
func retryAnswerCall[R any](ctx context.Context, session presenterSession, id string, attempt func() (R, bool, error)) R {
	var backoff runtimeBackoff
	for {
		result, again, err := attempt()
		if !again || ctx.Err() != nil {
			return result
		}
		logAnswerWait(id, err)
		if backoff.wait(ctx, sessionChanged(session)) != nil {
			return result
		}
	}
}

// retryRecordedRule writes the rule of an answer the runtime recorded.
func (p *questionPresenter) retryRecordedRule(ctx context.Context, id string) presentResult {
	operator, err := p.operator(ctx)
	if err != nil {
		return presentResult{Outcome: presentUnavailable, Stale: askclient.OperatorDecisionOutcomeUnavailable, Err: err}
	}
	var rules grants.RuleOperator = questionRules()
	if p.rules != nil {
		rules = p.rules()
	}
	answered, err := grants.RetryFirstUseRule(ctx, operator, rules, p.account, id)
	return presentResult{Outcome: presentAnswered, Answered: answered, Err: err}
}

// answerRetries reports an answer that ended on a call the runtime did not
// answer, rather than on an outcome: the question could not be read, the
// answer or its rule call was cut off and nothing released the answer, or
// the runtime could not read or write its book and recorded nothing.
func answerRetries(ctx context.Context, result presentResult) bool {
	if ctx.Err() != nil {
		return false
	}
	switch result.Outcome {
	case presentUnavailable:
		return result.Err == nil || callCutOff(result.Err)
	case presentAnswered:
		if typed := result.TypedAnswered; typed != nil {
			return typedAnswerRetries(*typed, result.Err)
		}
		if result.Err == nil {
			return result.Answered.Decision.Outcome == askclient.OperatorDecisionOutcomeUnavailable
		}
		return callCutOff(result.Err) && !result.Answered.NotSaved
	}
	return false
}

// typedAnswerRetries reports a typed permission answer that a later attempt
// repeats: its call was cut off, or the runtime could not read or write its
// book and recorded nothing.
func typedAnswerRetries(answered grants.PermissionAnswered, err error) bool {
	if err == nil {
		return answered.Decision.Outcome == askclient.OperatorDecisionOutcomeUnavailable
	}
	return callCutOff(err) && !answered.NotSaved && answered.Later == nil
}

// callCutOff reports a call that ended without the runtime's answer: its
// time ran out, or its connection closed or failed. Any other error is the
// runtime's refusal.
func callCutOff(err error) bool {
	if err == nil {
		return false
	}
	var timeout interface{ Timeout() bool }
	var errno syscall.Errno
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, io.ErrClosedPipe) || errors.Is(err, net.ErrClosed) || errors.Is(err, os.ErrClosed) ||
		errors.As(err, &errno) || errors.As(err, &timeout) && timeout.Timeout()
}

// slowAnswer is how long an answer and its rule may take before the log
// names their duration.
const slowAnswer = trayAnswerBudget

func logAnswerWait(id string, err error) {
	slog.Warn("the answer waits for the runtime: {cause}", "component", "question", "question", id, "cause", grants.PermissionErrorClass(err))
}

// logAnswerEnd names what became of the person's answer: recorded, how long
// it took when slow, and a failure with its reason.
func logAnswerEnd(id, option string, started time.Time, result presentResult) {
	took := time.Since(started).Round(time.Millisecond)
	decision := result.Answered.Decision
	notSaved := result.Answered.NotSaved
	if typed := result.TypedAnswered; typed != nil {
		decision, notSaved = typed.Decision, typed.NotSaved
	}
	switch {
	case result.Outcome == presentAnswered && decision.Outcome == askclient.OperatorDecisionOutcomeAnswered && decision.Record != nil:
		slog.Info("the person's answer {option} was recorded", "component", "question", "question", id, "option", option)
		if notSaved {
			slog.Warn("the answer's permission was not saved; the app asks again", "component", "question", "question", id)
		} else if result.Err != nil {
			slog.Warn("the answer's permission was not saved: {cause}", "component", "question", "question", id, "cause", grants.PermissionErrorClass(result.Err))
		}
	case result.Outcome == presentStale:
		slog.Warn("the answer {option} was not recorded: the question changed or ended ({stale})", "component", "question", "question", id, "option", option, "stale", result.Stale)
	case result.Outcome == presentDeferred:
		slog.Info("the answer {option} was not sent: the session changed", "component", "question", "question", id, "option", option)
	case result.Err != nil:
		slog.Warn("the answer {option} was not recorded: {cause}", "component", "question", "question", id, "option", option, "cause", grants.PermissionErrorClass(result.Err))
	default:
		slog.Info("the answer {option} ended: outcome {outcome}", "component", "question", "question", id, "option", option, "outcome", decision.Outcome)
	}
	if took >= slowAnswer {
		slog.Info("the answer and its save took {duration}", "component", "question", "question", id, "duration", took)
	}
}

// permissionAnswer is the person's answer to one typed permission request
// and the save of an Allow. The question window and the Permissions page
// send it the same way.
type permissionAnswer struct {
	operator func(context.Context) (presenterPermissionOperator, error)
	rules    grants.PermissionRuleOperator
	account  string
	id       string
	option   string
	// pending reports that current is the request the person saw, still
	// waiting for an answer.
	pending func(current asksapi.TypedPermissionDetails) bool
	// same reports that current carries the effect the person saw, whatever
	// its answer state.
	same func(current asksapi.TypedPermissionDetails) bool
	// deferred, when set, reports a session change that holds the answer.
	deferred func() bool
	// session, when set, wakes a waiting answer on a session change.
	session presenterSession
	// endsWithRuntime ends the answer when the runtime cannot be reached,
	// as a Panel click does: the next attempt waits only for a runtime that
	// answers again.
	endsWithRuntime bool
}

// settle sends the answer and saves an Allow, without a time limit of its
// own. It ends when the answer and its save are on record, when the runtime
// refuses them, or when the request no longer waits as the person saw it. A
// failed call waits for the runtime and reads the request again: an answer
// whose reply was lost but which the runtime recorded goes on to its save.
func (a permissionAnswer) settle(ctx context.Context) presentResult {
	started := time.Now()
	sent := false
	result := retryAnswerCall(ctx, a.session, a.id, func() (presentResult, bool, error) {
		result, again := a.once(ctx, &sent)
		return result, again, result.Err
	})
	logAnswerEnd(a.id, a.option, started, result)
	return result
}

// once makes one attempt and reports whether it ended on a failed call that
// a later attempt repeats. sent records that an answer was sent, so a
// recorded answer found later is this click's own.
func (a permissionAnswer) once(ctx context.Context, sent *bool) (presentResult, bool) {
	operator, err := a.operator(ctx)
	if err != nil {
		return presentResult{Outcome: presentUnavailable, Err: err}, !a.endsWithRuntime && callCutOff(err)
	}
	current, err := readTypedPermissionDetails(ctx, operator, a.account, a.id)
	if err != nil {
		return presentResult{Outcome: presentUnavailable, Err: err}, callCutOff(err)
	}
	read := current.Question.Question
	switch {
	case read.Outcome == askclient.OperatorQuestionOutcomeUnknown:
		return presentResult{Outcome: presentStale, Stale: askclient.OperatorDecisionOutcomeUnknown}, false
	case read.Outcome != askclient.OperatorQuestionOutcomeFound || read.Record == nil:
		return presentResult{Outcome: presentUnavailable}, true
	}
	if read.Record.Option == "" {
		if !a.pending(current) {
			return presentResult{Outcome: presentStale, Stale: askclient.OperatorDecisionOutcomeConflict}, false
		}
		if a.deferred != nil && a.deferred() {
			return presentResult{Outcome: presentDeferred}, false
		}
		*sent = true
		answered, err := grants.AnswerPermissionQuestion(ctx, operator, a.rules, a.account, a.id, a.option)
		return presentResult{Outcome: presentAnswered, TypedAnswered: &answered, Err: err}, typedAnswerRetries(answered, err)
	}
	// The request is answered: by this click's own answer whose reply was
	// lost, or by another answer that keeps its own state.
	if !*sent || read.Record.Option != a.option || read.AnsweredBy == nil || *read.AnsweredBy != askclient.AnswererOperator || !a.same(current) {
		return presentResult{Outcome: presentStale, Stale: askclient.OperatorDecisionOutcomeConflict, Recorded: read.Record.Option}, false
	}
	if a.option != "allow" {
		answered := grants.PermissionAnswered{Decision: askclient.OperatorDecision{Outcome: askclient.OperatorDecisionOutcomeAnswered, Record: read.Record}}
		return presentResult{Outcome: presentAnswered, TypedAnswered: &answered}, false
	}
	answered, err := grants.RetryPermissionEffect(ctx, operator, a.rules, a.account, a.id)
	return presentResult{Outcome: presentAnswered, TypedAnswered: &answered, Err: err}, typedAnswerRetries(answered, err)
}

// answerQuestionSettled answers a question from a Panel page and writes its
// rule, without a time limit of its own. A call cut off, or a runtime that
// could not read or write its book, waits for the runtime and answers again
// while the question still waits; an answer the runtime recorded while its
// reply was lost goes on to its rule. resolve reaches the runtime for each
// attempt; a runtime that cannot be reached ends the answer.
func answerQuestionSettled(ctx context.Context, resolve func(context.Context) (presenterOperator, error), rules grants.RuleOperator, account, id, option string) (grants.Answered, error) {
	type ended struct {
		answered grants.Answered
		err      error
	}
	sent := false
	out := retryAnswerCall(ctx, nil, id, func() (ended, bool, error) {
		operator, err := resolve(ctx)
		if err != nil {
			return ended{err: err}, false, err
		}
		if sent {
			read, err := operator.ReadAttributedQuestionContext(ctx, id)
			if err != nil {
				return ended{err: err}, callCutOff(err), err
			}
			if record := read.Question.Record; record != nil && record.Option == option && read.Question.AnsweredBy != nil && *read.Question.AnsweredBy == askclient.AnswererOperator {
				if option != "allow" {
					return ended{answered: grants.Answered{Decision: askclient.OperatorDecision{Outcome: askclient.OperatorDecisionOutcomeAnswered, Record: record}}}, false, nil
				}
				answered, err := grants.RetryFirstUseRule(ctx, operator, rules, account, id)
				return ended{answered, err}, callCutOff(err) && !answered.NotSaved, err
			}
		}
		answered, err := grants.AnswerQuestion(ctx, operator, rules, account, id, option)
		sent = true
		again := callCutOff(err) && !answered.NotSaved
		if err == nil {
			again = answered.Decision.Outcome == askclient.OperatorDecisionOutcomeUnavailable
		}
		return ended{answered, err}, again, err
	})
	return out.answered, out.err
}
