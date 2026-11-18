package main

import (
	asksapi "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"

	"context"
	"fmt"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	askclient "github.com/openabstractions/abstraction-asks/go/client"
)

// slowTrayOperator reports pending questions and answers each read after a
// part of the presenter's call budget, as a loaded runtime does.
type slowTrayOperator struct {
	ids []string
}

func (o slowTrayOperator) ObserveContext(_ context.Context, _ string, _ int64) (asksapi.OccurrenceChangePage, error) {
	changes := asksapi.OccurrenceChangePage{Outcome: askclient.OperatorPageOutcomePage, Next: "next"}
	for _, id := range o.ids {
		changes.Changes = append(changes.Changes, asksapi.OccurrenceChange{ID: id, Kind: asksapi.OccurrenceKindQuestion, State: asksapi.OccurrenceStatePending})
	}
	return changes, nil
}

func (o slowTrayOperator) ReadAttributedQuestionContext(ctx context.Context, id string) (askclient.AttributedQuestion, error) {
	read := time.NewTimer(trayCallBudget * 2 / 5)
	defer read.Stop()
	select {
	case <-ctx.Done():
		return askclient.AttributedQuestion{}, ctx.Err()
	case <-read.C:
	}
	record := askclient.RecordMetadata{ID: id, Key: asks.ApplicationCommandOnceKey, Asked: time.Now().UTC().Format(time.RFC3339Nano)}
	return askclient.AttributedQuestion{Question: askclient.OperatorQuestion{Outcome: askclient.OperatorQuestionOutcomeFound, Record: &record}}, nil
}

// ASK-O18: a present whose reads together take longer than one call budget
// still reaches the presenter; each read has its own budget.
func TestObserveTrayReadsEachPendingQuestionWithinItsOwnBudget(t *testing.T) {
	if !asks.AutomaticNativeQuestion(asks.ApplicationCommandOnceKey) {
		t.Fatal("the fixture key is not presented natively")
	}
	operator := slowTrayOperator{}
	for n := range 4 {
		operator.ids = append(operator.ids, fmt.Sprintf("%032x", n+1))
	}
	observed, err := observeTray(t.Context(), operator, nil, "", 0, nil)
	if err != nil {
		t.Fatal("the present failed once its reads outlasted one budget:", err)
	}
	if len(observed.fresh) != len(operator.ids) {
		t.Fatal("pending questions", observed.fresh)
	}
}
