package main

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	"github.com/openabstractions/abstraction-identity/listen"
)

func TestProviderRegistryRefreshDefersAgentQuestionRetirement(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), registry3Stall)
	defer cancel()
	p, d, _ := registry3LegacyFixture(t)
	t.Cleanup(func() { p.Close() })
	book, err := asks.LoadApplicationBook(filepath.Join(t.TempDir(), "questions.json"))
	if err != nil {
		t.Fatal(err)
	}
	code, err := applicationToken()
	if err != nil {
		t.Fatal(err)
	}
	question, outcome, err := book.AskApplicationFrom("provider-refresh", "OpenAbstractions", "retirement-test", asks.AgentUpdateKey,
		map[string]string{"code": code, "members": "Fixture", "membersmore": "", "memberslast": ""}, listen.Seen{}, asks.Publisher{})
	if err != nil || outcome != "pending" {
		t.Fatal(outcome, err)
	}
	if !d.lock(ctx) {
		t.Fatal(ctx.Err())
	}
	d.agentQuestions = &agentEnrollmentQuestions{a: &runtimeAsks{book: book}}
	// The predecessor read can leave a committed retirement for its outer
	// owner to drain once it has returned from Asks.
	d.agentUpdateRetired = append(d.agentUpdateRetired, applicationAgentUpdate{ID: code, Question: question.ID})
	d.mu.Unlock()

	entered, releaseBook := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseBook) }) }
	answerDone := make(chan error, 1)
	t.Cleanup(func() { release(); <-answerDone })
	refused := errors.New("fixture leaves the question pending")
	go func() {
		_, _, err := book.AnswerApplicationIfPendingAuthorized(question.ID, "update", func() error {
			close(entered)
			<-releaseBook
			return refused
		})
		answerDone <- err
		close(answerDone)
	}()
	select {
	case <-entered:
	case err := <-answerDone:
		t.Fatal("fixture never entered the Book", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	refreshed := make(chan struct{})
	t.Cleanup(func() { release(); <-refreshed })
	go func() {
		defer close(refreshed)
		p.refreshProgramRegistrations(ctx)
	}()
	select {
	case <-refreshed:
	case <-ctx.Done():
		t.Fatal("provider registry refresh waited for the Book")
	}
	release()
	if err := <-answerDone; !errors.Is(err, refused) {
		t.Fatal("the held Book callback did not finish as a refusal", err)
	}
	record, found, err := book.ApplicationRecord(question.ID)
	if err != nil || !found || !record.Pending() {
		t.Fatal("provider refresh consumed another owner's pending retirement", record, found, err)
	}
	if !d.lock(ctx) {
		t.Fatal(ctx.Err())
	}
	d.unlock()
	if record, found, err := book.ApplicationRecord(question.ID); err != nil || found {
		t.Fatal("normal directory release did not drain the pending retirement", record, found, err)
	}
}
