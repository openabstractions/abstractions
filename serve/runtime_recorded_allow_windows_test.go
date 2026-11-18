package main

import (
	"os"
	"syscall"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// holdExclusively opens path with no sharing, as a scanner holding the file
// does; the returned release closes it.
func holdExclusively(t *testing.T, path string) func() {
	t.Helper()
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	h, err := syscall.CreateFile(name, syscall.GENERIC_READ, 0, nil, syscall.OPEN_EXISTING, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	return func() { syscall.CloseHandle(h) }
}

// A rights store another program holds exclusively cannot be evaluated: the
// Allow waits, unchanged and with no notice, and the next completion after
// the store is let go saves it.
func TestRecordedAllowWaitsWhileTheStoreIsHeld(t *testing.T) {
	const action, resource = "abstraction.model/lookup", "hf"
	yes := true
	f, id := fenceFixture(t, func(f *operatorAllowFixture) {
		// A first edit writes the store the hold then takes.
		if edit, err := f.a.rights.policy.ChangeRule(f.revision(t), f.target, action, "other", rights.RuleEdit{Permit: &yes, By: f.panel, Exact: true}, func() error { return nil }); err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
			t.Fatal(edit, err)
		}
	})
	release := holdExclusively(t, f.path)
	flight := waitAllowFlight(t, f.a, id)
	release()
	if flight.outcome != allowWaiting {
		t.Fatalf("completion while held %+v", flight)
	}
	if record, found, err := f.a.book.ApplicationRecord(id); err != nil || !found || record.Option != "allow" {
		t.Fatalf("the held store lost the Allow: %t %v", found, err)
	}
	if flight := waitAllowFlight(t, f.a, id); flight.outcome != allowSaved {
		t.Fatalf("completion after release %+v", flight)
	}
	if d := f.a.rights.policy.Decide(f.target, action, resource); d.Outcome != rwire.DecisionOutcomePermitted {
		t.Fatalf("decision %+v", d)
	}
}

// After a restart the operators' waiting list comes from durable state: an
// Allow recorded before the restart and still without its rule is listed,
// and leaves the list once it is saved.
func TestWaitingAllowIsListedAfterRestart(t *testing.T) {
	const action = "abstraction.model/lookup"
	yes := true
	f, id := fenceFixture(t, func(f *operatorAllowFixture) {
		if edit, err := f.a.rights.policy.ChangeRule(f.revision(t), f.target, action, "other", rights.RuleEdit{Permit: &yes, By: f.panel, Exact: true}, func() error { return nil }); err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
			t.Fatal(edit, err)
		}
	})
	operators := f.a.rights.operators
	f.a.rights.policy.Close()
	f.reload(t, []string{action})
	f.a.rights.operators = operators
	if got := f.a.book.AwaitingEnforcement(); len(got) != 0 {
		t.Fatalf("a fresh process lists %v before start", got)
	}
	release := holdExclusively(t, f.path)
	f.a.completeRecordedAllows(t.Context())
	flight := waitAllowFlight(t, f.a, id)
	release()
	if flight.outcome != allowWaiting {
		t.Fatalf("completion while held %+v", flight)
	}
	if got := f.a.book.AwaitingEnforcement(); len(got) != 1 || got[0] != id {
		t.Fatalf("waiting after restart %v, want [%s]", got, id)
	}
	if flight := waitAllowFlight(t, f.a, id); flight.outcome != allowSaved {
		t.Fatalf("completion after release %+v", flight)
	}
	if got := f.a.book.AwaitingEnforcement(); len(got) != 0 {
		t.Fatalf("a saved Allow is still listed: %v", got)
	}
}

// A removal whose waiting Allows cannot be released, because the Book is
// held, answers unavailable and keeps the entry and the Allow; removed
// again once the Book reads, the Allow is released with it.
func TestRemovalWithAHeldBookKeepsTheEntry(t *testing.T) {
	f, id, d, operator, _ := removalFixture(t)
	release := holdExclusively(t, f.bookPath)
	r := d.remove(t.Context(), operator, "requester")
	release()
	if r.Outcome != wire.ApplicationOutcomeUnavailable {
		t.Fatalf("removal with a held Book: %+v", r)
	}
	if _, ok := d.descriptors["requester"]; !ok {
		t.Fatal("the entry went while its Allow stayed")
	}
	if record, found, err := f.a.book.ApplicationRecord(id); err != nil || !found || record.Option != "allow" {
		t.Fatalf("the Allow was lost: %t %v", found, err)
	}
	if r := d.remove(t.Context(), operator, "requester"); r.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal(r)
	}
	if _, found, err := f.a.book.ApplicationRecord(id); err != nil || found {
		t.Fatalf("the removed app's Allow stayed: %t %v", found, err)
	}
}

// The configured Panel's file is away when the Allow is completed, as Setup
// replacing files leaves it: the Allow waits, and once the file is back the
// next attempt opens the Panel again and saves the Allow in the same run.
func TestAPanelAwayKeepsTheAllowUntilItReturns(t *testing.T) {
	f := publishedFirstUseFixture(t)
	f.a.rights.panels = panelRoster{configured: []configuredPanel{{path: f.panel.Program, present: true}}}
	flight := waitAllowFlight(t, f.a, published090Allow)
	if flight.outcome != allowWaiting || flight.cause != "setter" {
		t.Fatalf("completion while the Panel is away %+v", flight)
	}
	if record, found, err := f.a.book.ApplicationRecord(published090Allow); err != nil || !found || record.Option != "allow" {
		t.Fatalf("the Panel being away lost the Allow: %t %v", found, err)
	}
	if err := os.WriteFile(f.panel.Program, []byte("the installed Panel"), 0o700); err != nil {
		t.Fatal(err)
	}
	if flight := waitAllowFlight(t, f.a, published090Allow); flight.outcome != allowSaved {
		t.Fatalf("completion once the Panel is back %+v", flight)
	}
	program := rwire.Subject{Account: f.target.Account, Program: `C:\oa-test\permission-allow\app.exe`}
	if d := f.a.rights.policy.Decide(program, "abstraction.model/lookup", "model:fixture"); d.Outcome != rwire.DecisionOutcomePermitted {
		t.Fatalf("decision %+v", d)
	}
}
