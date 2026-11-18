//go:build windows

package main

import (
	"context"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-identity/listen"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
)

// allowedConnect admits name's connect question as the registration does,
// for the manifest the app holds now, and answers it with the person's
// Allow. It returns the answered record.
func allowedConnect(t *testing.T, a *allowRun) asks.Record {
	t.Helper()
	name := a.k.selfName(allowApp)
	v, mark, ok := a.k.selfEntry(name)
	if !ok {
		t.Fatal("the app is not waiting")
	}
	requests, purposes, digest := a.d.shownManifest(a.ctx, allowApp, "Editor")
	if digest == "" {
		t.Fatal("the manifest has no digest")
	}
	key, err := selfRegisteredRequestKey()
	if err != nil {
		t.Fatal(err)
	}
	record, outcome, err := a.f.a.book.AskApplicationFrom(a.f.a.scope, a.f.a.display, key, asks.ConnectKey,
		map[string]string{"program": mark.boundProgram(v), "title": "Editor", "name": selfRegisteredSlot(allowApp), "requests": requests, "purposes": purposes, "digest": digest},
		listen.Seen{Why: "connect question fixture"}, asks.Publisher{})
	if err != nil || outcome != "pending" {
		t.Fatalf("admitting the question: %s %v", outcome, err)
	}
	if !a.k.setQuestion(name, mark.boundProgram(v), record.ID, mark.registrationRevision()) {
		t.Fatal("the question was not recorded with the registration")
	}
	answer(t, a.f, record.ID, "keep")
	a.k.apply(mustRecord(t, a, record.ID), name, mark.boundProgram(v))
	if a.state() != "enabled" {
		t.Fatalf("the allowed app: state %s", a.state())
	}
	return mustRecord(t, a, record.ID)
}

// connectRecords counts the Book's connect questions in every scope,
// answered and waiting.
func connectRecords(a *allowRun) (all, pending int) {
	records, _, err := a.f.a.book.ApplicationHistory()
	if err != nil {
		return -1, -1
	}
	for _, r := range records {
		if r.Key == asks.ConnectKey {
			all++
			if r.Pending() {
				pending++
			}
		}
	}
	return all, pending
}

// The person's one Allow connects an agent app once: the agent enrollment
// that follows joins the answered connect question for the same program,
// name and manifest, asks nothing, and enrolls the agent.
func TestOneConnectAgentEnrollmentJoinsTheAnsweredAllow(t *testing.T) {
	a := newAllowRun(t, nil)
	allowed := allowedConnect(t, a)
	agent1478Attach(t, a.selfRegisteredRun)
	a.d.operator = func(program string) bool { return oasetup.SamePrograms(program, a.f.panel.Program) }
	agent1478Set(t, a.selfRegisteredRun, allowApp, "", true)
	if all, pending := connectRecords(a); all != 1 || pending != 0 {
		t.Fatalf("the agent enrollment asked again: %d connect questions, %d waiting", all, pending)
	}
	if q := agent1478Question(t, a.selfRegisteredRun, allowApp); q.ID != allowed.ID {
		t.Fatalf("the enrollment waits on question %s, want the Allow %s", q.ID, allowed.ID)
	}
	agent1478Wait(t, a.selfRegisteredRun, allowApp, "enrolled")
}

// An Allow carried out after the person removed the app connects nothing,
// and the removal stays.
func TestOneConnectAllowAfterTheRemoveKeepsTheRemoval(t *testing.T) {
	a := newAllowRun(t, nil)
	name := a.k.selfName(allowApp)
	_, mark, ok := a.k.selfEntry(name)
	if !ok {
		t.Fatal("the app is not waiting")
	}
	revision := mark.registrationRevision()
	removal := a.d.v3.removalFor(allowApp, revision, time.Now())
	if err := a.d.v3.recordRemoval(a.ctx, removal); err != nil {
		t.Fatal(err)
	}
	a.d.mu.Lock()
	err := a.d.withRegistrationStorageLocked(a.ctx, func(map[string]wire.ApplicationDescriptor) error {
		next := map[string]applicationV3Registration{}
		for n, e := range a.d.v3.entries {
			if n != allowApp {
				next[n] = e
			}
		}
		if err := a.d.v3.persistLocked(a.ctx, next); err != nil {
			return err
		}
		delete(a.d.v3.entries, allowApp)
		return nil
	})
	a.d.unlock()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.WithValue(a.ctx, connectAnswerKey{}, connectAnswer{id: "0123456789abcdef0123456789abcdef", retained: []string{"0123456789abcdef0123456789abcdef"}})
	result := a.d.allowTurnOn(ctx, allowApp, revision, func() error { return nil })
	if result.Outcome == applications.ConnectOutcomeApplied || result.Outcome == applications.ConnectOutcomeUnchanged {
		t.Fatalf("the Allow after the Remove turned the app on: %+v", result)
	}
	all, err := a.d.v3.readRemovals(a.ctx)
	if err != nil {
		t.Fatal(err)
	}
	kept := false
	for _, r := range all.Removals {
		kept = kept || r.Application == allowApp
	}
	if !kept {
		t.Fatal("the Allow took the removal back")
	}
}
