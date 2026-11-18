//go:build windows

package main

import (
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-identity/fileid"
)

// The Panel fixture: an installed integration turned off and turned on
// again was gone from the page, and registering it again read removed.
// Turn on gives it back in one press: registered from its installed image,
// its row on the page and connected, and the app registering itself after
// that is never refused as removed.
func TestTurnOffThenTurnOnConnectsAgain(t *testing.T) {
	run, root := newIntegrationRun(t)
	placeIntegration(t, run, root)
	run.discover(t)
	entry, _, ok := run.entry()
	if !ok {
		t.Fatal("the installed integration is not registered")
	}
	gateway := &applicationV3Gateway{directory: run.d, policy: run.f.a.rights}
	host := joinPressWork(t, &applicationsHost{directory: run.d, v3: gateway})
	allow := func() error { return nil }
	run.d.operator = func(program string) bool { return oasetup.SamePrograms(program, run.f.panel.Program) }
	removed := run.d.removeForPerson(run.ctx, run.f.panel, applications.ChangeRequest{Application: "comfyui", ExpectedRevision: entry.Revision}, allow)
	if removed.Outcome != applications.OutcomeApplied {
		t.Fatalf("turn off: %+v", removed)
	}
	on := host.turnOn(run.ctx, run.f.panel, applications.ChangeRequest{Application: "comfyui", ExpectedRevision: removed.Revision}, allow)
	if on.Outcome != applications.ConnectOutcomeApplied && on.Outcome != applications.ConnectOutcomeUnchanged {
		t.Fatalf("turn on: %+v", on)
	}
	if _, _, ok := run.entry(); !ok {
		t.Fatal("Turn on left the app unregistered: it is gone from the page")
	}
	// Turn on answers first; the row reads Connecting until the app's
	// settings are written.
	page := run.d.observeConnections(run.ctx, run.f.panel, "", 0, allow)
	for len(page.Applications) == 1 && page.Applications[0].State == applications.ConnectionStateConnecting {
		waitMs := int64(0)
		if deadline, ok := t.Deadline(); ok {
			waitMs = time.Until(deadline).Milliseconds() / 2
		}
		if waitMs <= 0 {
			break
		}
		page = run.d.observeConnections(run.ctx, run.f.panel, page.Cursor, waitMs, allow)
	}
	if len(page.Applications) != 1 || page.Applications[0].State != applications.ConnectionStateConnected {
		t.Fatalf("the Apps page after Turn on: %+v", page)
	}
	if out := run.d.registerApplicationV3(run.ctx, run.subject, fileid.Self, run.program, ""); out.Reason == "removed" {
		t.Fatalf("the app registering itself after Turn on: %+v", out)
	}
}

// A permission the person gave the app before Turn off holds again after
// Turn on: Turn off ends the connection and keeps the person's decisions.
func TestTurnOffThenTurnOnKeepsEarlierPermissions(t *testing.T) {
	run, root := newIntegrationRun(t)
	placeIntegration(t, run, root)
	run.discover(t)
	entry, _, ok := run.entry()
	if !ok {
		t.Fatal("the installed integration is not registered")
	}
	policy := run.f.a.rights.policy
	if err := policy.RegisterAction(ActionApplicationRead); err != nil {
		t.Fatal(err)
	}
	if err := policy.Set(run.subject, ActionApplicationRead, "app:comfyui", true); err != nil {
		t.Fatal(err)
	}
	gateway := &applicationV3Gateway{directory: run.d, policy: run.f.a.rights}
	host := joinPressWork(t, &applicationsHost{directory: run.d, v3: gateway})
	allow := func() error { return nil }
	run.d.operator = func(program string) bool { return oasetup.SamePrograms(program, run.f.panel.Program) }
	removed := run.d.removeForPerson(run.ctx, run.f.panel, applications.ChangeRequest{Application: "comfyui", ExpectedRevision: entry.Revision}, allow)
	if removed.Outcome != applications.OutcomeApplied {
		t.Fatalf("turn off: %+v", removed)
	}
	on := host.turnOn(run.ctx, run.f.panel, applications.ChangeRequest{Application: "comfyui", ExpectedRevision: removed.Revision}, allow)
	if on.Outcome != applications.ConnectOutcomeApplied && on.Outcome != applications.ConnectOutcomeUnchanged {
		t.Fatalf("turn on: %+v", on)
	}
	if d := policy.Decide(run.subject, ActionApplicationRead, "app:comfyui"); d.Outcome != rwire.DecisionOutcomePermitted {
		t.Fatalf("the earlier permission after Turn off and Turn on: %+v", d)
	}
}

// Not now, then Turn on on the Apps page, then the app registering itself
// again: the Not now is gone, the app stays connected, and no question
// appears.
func TestTurnOnAfterNotNowThenRegistrationStaysOn(t *testing.T) {
	run, root := newIntegrationRun(t)
	placeIntegration(t, run, root)
	run.discover(t)
	entry, _, ok := run.entry()
	if !ok {
		t.Fatal("the installed integration is not registered")
	}
	// The person's Not now, recorded as the answer's apply records it.
	run.d.rememberNotNow(run.ctx, "comfyui", run.program, "not-now-question", time.Now())
	if _, held := run.d.notNowFor(run.ctx, "comfyui", run.program); !held {
		t.Fatal("the Not now was not recorded")
	}
	gateway := &applicationV3Gateway{directory: run.d, policy: run.f.a.rights}
	host := joinPressWork(t, &applicationsHost{directory: run.d, v3: gateway})
	allow := func() error { return nil }
	run.d.operator = func(program string) bool { return oasetup.SamePrograms(program, run.f.panel.Program) }
	on := host.turnOn(run.ctx, run.f.panel, applications.ChangeRequest{Application: "comfyui", ExpectedRevision: entry.Revision}, allow)
	if on.Outcome != applications.ConnectOutcomeApplied && on.Outcome != applications.ConnectOutcomeUnchanged {
		t.Fatalf("turn on: %+v", on)
	}
	if _, held := run.d.notNowFor(run.ctx, "comfyui", run.program); held {
		t.Fatal("Turn on left the Not now")
	}
	if out := run.d.registerApplicationV3(run.ctx, run.subject, fileid.Self, run.program, ""); out.Reason == "removed" {
		t.Fatalf("the app registering itself after Turn on: %+v", out)
	}
	if _, held := run.d.notNowFor(run.ctx, "comfyui", run.program); held {
		t.Fatal("the registration after Turn on brought the Not now back")
	}
	if e, _, ok := run.entry(); !ok || e.State != "enabled" {
		t.Fatalf("the app after registering again: %+v %v", e, ok)
	}
	if pending := run.f.a.book.List(true); len(pending) != 0 {
		t.Fatalf("the registration after Turn on raised %d questions", len(pending))
	}
}
