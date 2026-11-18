package main

import (
	asksapi "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"

	"context"
	"slices"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	askclient "github.com/openabstractions/abstraction-asks/go/client"
	facade "github.com/openabstractions/abstraction-facade/go"
)

// trayDisplayName names the program in its own dialog titles.
const trayDisplayName = "OpenAbstractions Panel"

// trayCallBudget bounds one presenter call to the runtime that waits for
// nothing: a claim, a read or a release.
const trayCallBudget = 2 * time.Second

// trayAnnouncer remembers, for the life of the tray process, which questions
// it has already announced. An id it has announced once is never announced
// again, whether the question is later answered, retired, or (were an id
// ever reused, which the runtime does not do) pending again.
type trayAnnouncer struct {
	seen        map[string]bool
	choicesSeen map[string]bool
	// requeue holds the questions to announce again whose answer ended
	// unsent after their window closed. The loop that owns the announcer
	// forgets them.
	requeue *questionRequeue
}

func newTrayAnnouncer() *trayAnnouncer {
	return &trayAnnouncer{seen: map[string]bool{}, choicesSeen: map[string]bool{}, requeue: newQuestionRequeue()}
}

// forgetRequeued forgets every requeued question and reports whether there
// was one. Only the loop that owns the announcer calls it.
func (a *trayAnnouncer) forgetRequeued() bool {
	ids := a.requeue.take()
	for _, id := range ids {
		a.forget(id)
	}
	return len(ids) > 0
}

// forget lets a question dismissed because Windows locked the session be
// announced again after the person returns to the interactive desktop.
func (a *trayAnnouncer) forget(id string) { delete(a.seen, id) }

// update takes pending and answered records alike and returns the pending records not yet announced, marking them announced.
// "Empty option means pending" (asks.thrift RecordMetadata).
func (a *trayAnnouncer) update(records []askclient.RecordMetadata) []askclient.RecordMetadata {
	var fresh []askclient.RecordMetadata
	for _, record := range records {
		if !asks.AutomaticNativeQuestion(record.Key) || record.Option != "" || a.seen[record.ID] {
			continue
		}
		a.seen[record.ID] = true
		fresh = append(fresh, record)
	}
	return fresh
}

// resolveTrayOperator resolves the asks operator the tray observes through;
// tests replace it with an operator over a fake frame server.
var resolveTrayOperator = func(ctx context.Context, machine *facade.Machine) (*askclient.Operator, error) {
	return machine.ResolveAsksOperator(ctx, facade.Requirements{Scope: facade.ScopeLocal})
}

// trayOperator is the part of operator@1 the tray observes and reads through.
type trayOperator interface {
	questionObserver
	ReadAttributedQuestionContext(context.Context, string) (askclient.AttributedQuestion, error)
}

// trayChanges is one observation of the asks Book (ASK-O18) as the tray
// reads it.
type trayChanges struct {
	// fresh are the automatic native questions newly pending, in Asked
	// order, each read through the operator read its kind names.
	fresh []askclient.RecordMetadata
	// settled are the ids whose change left them no longer pending.
	settled []string
	// quiet is a wait that ended with no change.
	quiet bool
	// next is the cursor of the next observation; empty after a gap.
	next string
}

// observeTray waits at most waitMS for question and permission changes after
// cursor and reads each newly pending one. An empty cursor reads every
// pending occurrence. A nil announcer reports every pending automatic
// question; otherwise each is reported once. Any refusal or failed read is an
// error and the caller observes from the same cursor again.
func observeTray(ctx context.Context, operator trayOperator, permissions func(context.Context) (presenterPermissionOperator, error),
	cursor string, waitMS int64, announcer *trayAnnouncer) (trayChanges, error) {
	changes, err := operator.ObserveContext(ctx, cursor, waitMS)
	if err != nil {
		return trayChanges{}, err
	}
	switch changes.Outcome {
	case askclient.OperatorPageOutcomePage:
	case askclient.OperatorPageOutcomeGap:
		return trayChanges{}, nil
	default:
		return trayChanges{}, errObserveRefused{changes.Outcome}
	}
	result := trayChanges{quiet: len(changes.Changes) == 0, next: changes.Next}
	// Each read has its own budget: a present of many pending occurrences
	// reads them all, and one budget shared by every read would refuse the
	// whole observation once enough are pending.
	var questions, typed []askclient.RecordMetadata
	var permission presenterPermissionOperator
	for _, change := range changes.Changes {
		if change.State != asksapi.OccurrenceStatePending {
			result.settled = append(result.settled, change.ID)
			continue
		}
		read, cancel := context.WithTimeout(ctx, trayCallBudget)
		switch change.Kind {
		case asksapi.OccurrenceKindQuestion:
			current, err := operator.ReadAttributedQuestionContext(read, change.ID)
			cancel()
			if err != nil {
				return trayChanges{}, err
			}
			if q := current.Question; q.Outcome == askclient.OperatorQuestionOutcomeFound && q.Record != nil && q.Record.ID == change.ID {
				questions = append(questions, *q.Record)
			}
		case asksapi.OccurrenceKindPermission:
			if permission == nil {
				if permission, err = permissions(read); err != nil {
					cancel()
					return trayChanges{}, err
				}
			}
			details, err := permission.ReadPermissionDetailsContext(read, change.ID)
			cancel()
			if err != nil {
				return trayChanges{}, err
			}
			if q := details.Question.Question; q.Outcome == askclient.OperatorQuestionOutcomeFound && q.Record != nil &&
				q.Record.ID == change.ID && q.Record.Key == asksTypedPermissionKey {
				typed = append(typed, *q.Record)
			}
		default:
			cancel()
		}
	}
	pending := orderTrayQuestions(questions, typed)
	if announcer == nil {
		announcer = newTrayAnnouncer()
	}
	result.fresh = announcer.update(pending)
	return result, nil
}

// orderTrayQuestions merges the two operator routes by the Book's Asked time.
// Equal times keep their existing source order. Unreadable times sort last.
func orderTrayQuestions(records, typed []askclient.RecordMetadata) []askclient.RecordMetadata {
	records = append(slices.Clone(records), typed...)
	slices.SortStableFunc(records, func(a, b askclient.RecordMetadata) int {
		at, aErr := time.Parse(time.RFC3339Nano, a.Asked)
		bt, bErr := time.Parse(time.RFC3339Nano, b.Asked)
		switch {
		case aErr != nil && bErr != nil:
			return 0
		case aErr != nil:
			return 1
		case bErr != nil:
			return -1
		default:
			return at.Compare(bt)
		}
	})
	return records
}
