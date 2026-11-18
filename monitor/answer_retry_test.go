package main

import (
	asksapi "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"

	"context"
	"io"
	"sync"
	"testing"

	askclient "github.com/openabstractions/abstraction-asks/go/client"
	rightsclient "github.com/openabstractions/abstraction-rights/go/client"
)

// unavailableOncePermissions answers the first Allow with the runtime's
// "unavailable" and no error, as when the runtime cannot read or write its
// book. The first answer is held until release closes.
type unavailableOncePermissions struct {
	*fakePermissionOperator
	release <-chan struct{}
	once    sync.Once
}

func (o *unavailableOncePermissions) AnswerPermissionIfPendingContext(ctx context.Context, id, option string) (askclient.OperatorDecision, error) {
	first := false
	o.once.Do(func() { first = true })
	if first {
		<-o.release
		return askclient.OperatorDecision{Outcome: askclient.OperatorDecisionOutcomeUnavailable}, nil
	}
	return o.fakePermissionOperator.AnswerPermissionIfPendingContext(ctx, id, option)
}

// The runtime replies "unavailable" to the person's Allow after the window
// closed. The presenter sends the Allow again once the runtime answers, and
// the Allow is saved once.
func TestAskWindowSendsAnAllowAgainAfterTheBookWasUnavailable(t *testing.T) {
	record, operator := messagePermissionPresenterFixture(t)
	release := make(chan struct{})
	unavailable := &unavailableOncePermissions{fakePermissionOperator: operator, release: release}
	rules := &fakePermissionRules{}
	surface := &resultWindowSurface{option: "allow", afterClose: func() { close(release) }}
	presenter := nativeTypedPresenter(unlockedSession(), surface, operator, rules)
	presenter.permissions = func(context.Context) (presenterPermissionOperator, error) { return unavailable, nil }
	result := presenter.present(t.Context(), record)
	if !surface.closedAtOnce() {
		t.Fatalf("the window must close on the click: timedOut=%t sentence=%q", surface.timedOut, surface.sentence)
	}
	end, notices := collectNotices(t, result)
	if len(notices) != 0 {
		t.Fatalf("a saved Allow posted notices: %+v", notices)
	}
	if end.Err != nil || end.TypedAnswered == nil || end.TypedAnswered.Edit == nil || end.TypedAnswered.Edit.Outcome != rightsclient.PolicyEditOutcomeApplied ||
		len(rules.applied) != 1 || len(operator.answers) != 1 {
		t.Fatalf("the Allow must be sent again and saved once: end=%+v applied=%v answers=%v", end, rules.applied, operator.answers)
	}
}

// choiceLateRuntime makes the first choice wait for release; it then
// replies "unavailable" when unavailable is set, or records the choice and
// loses the reply.
type choiceLateRuntime struct {
	*fakeChoiceOperator
	release     <-chan struct{}
	unavailable bool
	once        sync.Once
}

func (o *choiceLateRuntime) AnswerChoiceContext(ctx context.Context, id, option string) (asksapi.ChoiceDecision, error) {
	first := false
	o.once.Do(func() { first = true })
	if !first {
		return o.fakeChoiceOperator.AnswerChoiceContext(ctx, id, option)
	}
	<-o.release
	if o.unavailable {
		return asksapi.ChoiceDecision{Outcome: asksapi.ChoiceDecisionOutcomeUnavailable}, nil
	}
	_, _ = o.fakeChoiceOperator.AnswerChoiceContext(ctx, id, option)
	return asksapi.ChoiceDecision{}, io.ErrUnexpectedEOF
}

// A shared choice whose answer the runtime could not record, or whose reply
// was lost, ends answered with the person's option, sent no more than the
// runtime needed.
func TestChoiceAnswerRetriesUntilTheRuntimeRecordsIt(t *testing.T) {
	for _, unavailable := range []bool{true, false} {
		record := choiceFixture()
		operator := &fakeChoiceOperator{record: record}
		release := make(chan struct{})
		close(release)
		late := &choiceLateRuntime{fakeChoiceOperator: operator, release: release, unavailable: unavailable}
		surface := &fakeSurface{option: "allow"}
		p := choiceTestPresenter(t, operator, surface)
		p.choices = func(context.Context) (presenterChoiceOperator, error) { return late, nil }
		result := p.presentChoice(t.Context(), record)
		if result.Outcome != presentAnswered || result.Err != nil || result.Decision.Outcome != asksapi.ChoiceDecisionOutcomeAnswered ||
			result.Decision.Record == nil || result.Decision.Record.Answer.Option != "allow" || len(operator.decisions) != 1 {
			t.Fatalf("unavailable=%t: result=%+v decisions=%v", unavailable, result, operator.decisions)
		}
	}
}
