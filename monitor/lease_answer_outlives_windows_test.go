//go:build windows && !panel

package main

import (
	"context"
	"os"
	"sync/atomic"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	askclient "github.com/openabstractions/abstraction-asks/go/client"
	"github.com/openabstractions/abstraction-facade/go/grants"
	"github.com/openabstractions/abstraction-facade/go/probe"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	rightsclient "github.com/openabstractions/abstraction-rights/go/client"
)

// leasedResultSurface is the Ask window under a presentation lease: the
// person's click begins the commit and the window closes at once.
type leasedResultSurface struct{ *resultWindowSurface }

func (s leasedResultSurface) AskLeased(_ context.Context, occurrence bookOccurrence, start func() bool, shown func()) (string, error) {
	if !start() {
		return "", errPromptNotShown
	}
	shown()
	return s.Ask(occurrence)
}

// heldAnswerOperator is the runtime's operator whose answer call is still on
// its way when the presentation ends: it waits for held, then answers on the
// caller's context as the transport does.
type heldAnswerOperator struct {
	*askclient.Operator
	held <-chan struct{}
}

func (o heldAnswerOperator) AnswerQuestionIfPendingContext(ctx context.Context, id, option string) (askclient.OperatorDecision, error) {
	<-o.held
	return o.Operator.AnswerQuestionIfPendingContext(ctx, id, option)
}

func (o heldAnswerOperator) AnswerQuestionContext(ctx context.Context, id, option string) (askclient.OperatorDecision, error) {
	<-o.held
	return o.Operator.AnswerQuestionContext(ctx, id, option)
}

// heldPermissionOperator is a typed permission's operator whose answer call
// is still on its way when the presentation ends.
type heldPermissionOperator struct {
	*fakePermissionOperator
	held <-chan struct{}
}

func (o heldPermissionOperator) AnswerPermissionIfPendingContext(ctx context.Context, id, option string) (askclient.OperatorDecision, error) {
	<-o.held
	if err := ctx.Err(); err != nil {
		return askclient.OperatorDecision{}, err
	}
	return o.fakePermissionOperator.AnswerPermissionIfPendingContext(ctx, id, option)
}

// countedRules writes a first-use rule on the caller's context and counts it.
type countedRules struct {
	*fakeRules
	applied atomic.Int32
}

func (r *countedRules) ApplyFirstUseAllowContext(ctx context.Context, expected, _ string) (rightsclient.PolicyEdit, error) {
	if err := ctx.Err(); err != nil {
		return rightsclient.PolicyEdit{}, err
	}
	r.applied.Add(1)
	return rightsclient.PolicyEdit{Outcome: rightsclient.PolicyEditOutcomeApplied, Revision: expected + "+1"}, nil
}

func leaseTestBook(t *testing.T) (*asks.Book, *askclient.Operator) {
	return trayTestBook(t, func(peer *identity.Peer) (string, bool) {
		process, err := peer.Process.AtLeast(identity.ProofKernel)
		return "fixture-desktop", err == nil && process.PID == os.Getpid()
	})
}

// The person's click closes a leased question window and the presentation
// ends while the answer is still on its way. The answer and its rule are
// recorded once: the end of the lease does not end the answer.
func TestALeasedAnswerOutlivesItsPresentation(t *testing.T) {
	t.Run("question", func(t *testing.T) {
		book, operator := leaseTestBook(t)
		id := ask(t, book, "held", "opencode.exe", "abstraction.model/lookup", "hf")
		records, err := listPresenterQuestions(t.Context(), operator)
		if err != nil || len(records) != 1 || records[0].ID != id {
			t.Fatalf("question %+v: %v", records, err)
		}
		lease, _, err := claimPopup(t.Context(), operator, "")
		if err != nil || lease == nil || lease.claim.ID != id {
			t.Fatalf("claim %v: %v", lease, err)
		}
		held := make(chan struct{})
		rules := &countedRules{fakeRules: &fakeRules{}}
		presenter := &questionPresenter{
			session:  unlockedSession(),
			surface:  leasedResultSurface{&resultWindowSurface{option: "allow"}},
			operator: func(context.Context) (presenterOperator, error) { return heldAnswerOperator{operator, held}, nil },
			rules:    func() grants.RuleOperator { return rules },
			account:  probe.Self().Account,
		}
		result := lease.run(t.Context(), func(ctx context.Context) presentResult { return presenter.present(ctx, records[0]) })
		close(held)
		end := awaitAnswer(t.Context(), result)
		saved, _, err := book.ApplicationRecord(id)
		if err != nil || saved.Option != "allow" || rules.applied.Load() != 1 || end.Err != nil {
			t.Fatalf("the Allow and its rule must be recorded once: option=%q rules=%d end=%+v err=%v", saved.Option, rules.applied.Load(), end, err)
		}
	})
	t.Run("typed permission", func(t *testing.T) {
		book, operator := leaseTestBook(t)
		id := ask(t, book, "held", "opencode.exe", "abstraction.model/lookup", "hf")
		lease, _, err := claimPopup(t.Context(), operator, "")
		if err != nil || lease == nil || lease.claim.ID != id {
			t.Fatalf("claim %v: %v", lease, err)
		}
		record, permissions := messagePermissionPresenterFixture(t)
		record.ID = id
		permissions.details.Question.Question.Record = &record
		held := make(chan struct{})
		rules := &fakePermissionRules{}
		presenter := nativeTypedPresenter(unlockedSession(), leasedResultSurface{&resultWindowSurface{option: "allow"}}, permissions, rules)
		presenter.permissions = func(context.Context) (presenterPermissionOperator, error) {
			return heldPermissionOperator{permissions, held}, nil
		}
		result := lease.run(t.Context(), func(ctx context.Context) presentResult { return presenter.present(ctx, record) })
		close(held)
		end := awaitAnswer(t.Context(), result)
		if end.Err != nil || len(permissions.answers) != 1 || len(rules.applied) != 1 {
			t.Fatalf("the Allow and its save must be recorded once: answers=%v applied=%v end=%+v", permissions.answers, rules.applied, end)
		}
	})
	t.Run("handed question", func(t *testing.T) {
		// The presenter program's -present mode: the handed question is shown
		// under its lease and the process waits for the answer to end.
		book, operator := leaseTestBook(t)
		_, fixture, fake := setupOccurrenceFixture(t)
		q, outcome, err := book.AskApplication("runtime", "runtime", "setup", asks.SetupModelsKey, fake.contents[fixture.ID].Content.Slots, listen.Seen{})
		if err != nil || outcome != "pending" {
			t.Fatal(outcome, err)
		}
		read, err := operator.ReadAttributedQuestionContext(t.Context(), q.ID)
		if err != nil || read.Question.Record == nil {
			t.Fatal(read, err)
		}
		held := make(chan struct{})
		presenter := &questionPresenter{
			session:  unlockedSession(),
			surface:  leasedResultSurface{&resultWindowSurface{option: "setup"}},
			operator: func(context.Context) (presenterOperator, error) { return heldAnswerOperator{operator, held}, nil },
			rules:    func() grants.RuleOperator { return &countedRules{fakeRules: &fakeRules{}} },
			account:  probe.Self().Account,
		}
		result := awaitHandedPopup(t.Context(), operator, *read.Question.Record, func(ctx context.Context) presentResult {
			return presenter.present(ctx, *read.Question.Record)
		})
		close(held)
		end := awaitAnswer(context.Background(), result)
		saved, _, err := book.ApplicationRecord(q.ID)
		if err != nil || saved.Option != "setup" || end.Err != nil {
			t.Fatalf("the handed answer must be recorded: option=%q end=%+v err=%v", saved.Option, end, err)
		}
	})
}

// The lease is lost at the moment of the click, before the window reports
// itself shown. The answer runs on, and the question counts as shown: the
// next claim does not offer it again while its answer runs.
func TestAnAnswerGivenAsTheLeaseIsLostCountsAsShown(t *testing.T) {
	book, operator := leaseTestBook(t)
	id := ask(t, book, "lost", "opencode.exe", "abstraction.model/lookup", "hf")
	lease, _, err := claimPopup(t.Context(), operator, "")
	if err != nil || lease == nil || lease.claim.ID != id {
		t.Fatalf("claim %v: %v", lease, err)
	}
	running := make(chan presentResult)
	lease.run(t.Context(), func(context.Context) presentResult {
		return presentResult{Outcome: presentClosed, Later: running}
	})
	next, _, err := claimPopup(t.Context(), operator, "")
	if err != nil || next != nil {
		t.Fatalf("the question was offered again while its answer runs: %+v %v", next, err)
	}
}
