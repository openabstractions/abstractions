package main

import (
	"context"
	"path/filepath"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// removalFixture registers the fenced Allow's asker as an app of a real
// directory whose removals release waiting Allows in the fixture's Book.
func removalFixture(t *testing.T) (*operatorAllowFixture, string, *applicationDirectory, rwire.Subject, wire.ApplicationDescriptor) {
	t.Helper()
	f, id := fenceFixture(t, nil)
	operator := rwire.Subject{Account: f.target.Account, Program: filepath.Join(t.TempDir(), "operator.exe")}
	d, err := openTestApplications(t.TempDir(), f.target.Account, func(context.Context, rwire.Subject, string, string) (bool, error) { return true, nil })
	if err != nil {
		t.Fatal(err)
	}
	d.allowsRemoved = f.a.releaseAllowsOf
	descriptor := wire.ApplicationDescriptor{Name: "requester", Program: f.target.Program, Title: "Requester"}
	if r := d.register(t.Context(), operator, descriptor); r.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal(r)
	}
	return f, id, d, operator, descriptor
}

// Removing an app releases its waiting Allow in the Book before the entry
// goes; the same name registered again is asked afresh.
func TestRemovalReleasesTheWaitingAllowFirst(t *testing.T) {
	const action, resource = "abstraction.model/lookup", "hf"
	f, id, d, operator, descriptor := removalFixture(t)
	var entryAtRelease bool
	d.allowsRemoved = func(name, program string) error {
		_, entryAtRelease = d.descriptors["requester"]
		return f.a.releaseAllowsOf(name, program)
	}
	if r := d.remove(t.Context(), operator, "requester"); r.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal(r)
	}
	if !entryAtRelease {
		t.Fatal("the Allow was released after the entry went")
	}
	if _, found, err := f.a.book.ApplicationRecord(id); err != nil || found {
		t.Fatalf("the removed app's Allow stayed: %t %v", found, err)
	}
	if r := d.register(t.Context(), operator, descriptor); r.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal(r)
	}
	if again := f.a.admit(t.Context(), f.target, nil, action, resource); again == "" || again == id {
		t.Fatalf("no fresh question: %q", again)
	}
}

// A removal that stops between the Book's release and the entry's removal,
// as a crash does, leaves an app that asks again: the entry removed later
// and registered again under the same name gets no old Allow.
func TestRemovalCrashBetweenReleaseAndRemovalAsksAfresh(t *testing.T) {
	const action, resource = "abstraction.model/lookup", "hf"
	f, id, d, operator, descriptor := removalFixture(t)
	if _, err := d.releaseAllowsBeforeRemoval(t.Context(), "requester", func() string { return d.descriptors["requester"].Program }); err != nil {
		t.Fatal(err)
	}
	if _, ok := d.descriptors["requester"]; !ok {
		t.Fatal("the release removed the entry")
	}
	if flight := waitAllowFlight(t, f.a, id); flight.outcome != allowNotRecorded {
		t.Fatalf("completion after the crash %+v", flight)
	}
	if r := d.remove(t.Context(), operator, "requester"); r.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal(r)
	}
	if r := d.register(t.Context(), operator, descriptor); r.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal(r)
	}
	if again := f.a.admit(t.Context(), f.target, nil, action, resource); again == "" || again == id {
		t.Fatalf("no fresh question: %q", again)
	}
	if dd := f.a.rights.policy.Decide(f.target, action, resource); dd.Outcome != rwire.DecisionOutcomeNotGranted {
		t.Fatalf("decision %+v", dd)
	}
}

// A removal whose conditions do not hold releases nothing: an unknown name
// leaves the waiting Allow, which is then saved.
func TestRefusedRemovalKeepsTheWaitingAllow(t *testing.T) {
	f, id, d, operator, _ := removalFixture(t)
	if r := d.remove(t.Context(), operator, "someone-else"); r.Outcome != wire.ApplicationOutcomeUnknown {
		t.Fatal(r)
	}
	if flight := waitAllowFlight(t, f.a, id); flight.outcome != allowSaved {
		t.Fatalf("completion %+v", flight)
	}
}

// A pair Allow whose resource names a removed app is released with it,
// though its subject is another program.
func TestRemovalReleasesPairsNamingTheApp(t *testing.T) {
	f := newOperatorAllowFixture(t, []string{rights.MetaAnswerAction})
	q := f.question(t, rights.MetaAnswerAction, "app:requester")
	if _, outcome, err := f.a.book.AnswerLegacyApplicationAs(q.ID, "allow", true, f.panel.Program, nil); err != nil || outcome != "answered" {
		t.Fatal(outcome, err)
	}
	if err := f.a.releaseAllowsOf("requester", filepath.Join(t.TempDir(), "requester.exe")); err != nil {
		t.Fatal(err)
	}
	if _, found, err := f.a.book.ApplicationRecord(q.ID); err != nil || found {
		t.Fatalf("the pair naming the removed app stayed: %t %v", found, err)
	}
}
