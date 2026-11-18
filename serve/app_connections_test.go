package main

import (
	"fmt"
	"os"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
)

// The Apps page's one read, through the runtime's composed rights,
// applications directory and removal records: a registered app reads
// connected, a waiting reader wakes on a failed connection with its cause, a
// check that got no answer keeps reading couldn't check, the person's Turn
// off reads turned off, and a caller other than the Panel is refused.
func TestObserveConnectionsDrawsEveryState(t *testing.T) {
	run := newRemovalRun(t)
	panel := func() error { return nil }
	if out := run.register("comfyui", "ComfyUI"); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("register: %+v", out)
	}
	first := run.d.observeConnections(t.Context(), run.panel, "", 0, panel)
	if first.Outcome != applications.OutcomePage || len(first.Applications) != 1 ||
		first.Applications[0].State != applications.ConnectionStateConnected || first.Applications[0].Title != "ComfyUI" {
		t.Fatalf("first read: %+v", first)
	}
	woke := make(chan applications.ApplicationConnectionPage, 1)
	go func() { woke <- run.d.observeConnections(t.Context(), run.panel, first.Cursor, 30000, panel) }()
	const cause = "Can't write ComfyUI's settings because the file is in use."
	run.d.connections.update("comfyui", func(r *appConnection) { r.Failure = cause })
	var failed applications.ApplicationConnectionPage
	select {
	case failed = <-woke:
	case <-t.Context().Done():
		t.Fatal("the waiting read did not wake")
	}
	if a := failed.Applications[0]; a.State != applications.ConnectionStateFailed || a.Reason != cause || failed.Cursor == first.Cursor {
		t.Fatalf("after a failed connection: %+v", failed)
	}
	run.d.connections.update("comfyui", func(r *appConnection) {
		r.Failure, r.Checked, r.Connected, r.CheckReason = "", false, true, "Its helper did not answer."
	})
	if a := run.d.observeConnections(t.Context(), run.panel, "", 0, panel).Applications[0]; a.State != applications.ConnectionStateCouldntCheck || a.Reason == "" {
		t.Fatalf("an unanswered check: %+v", a)
	}
	if removed := run.removeForPerson("comfyui"); removed.Outcome != applications.OutcomeApplied {
		t.Fatalf("turn off: %+v", removed)
	}
	if page := run.d.observeConnections(t.Context(), run.panel, "", 0, panel); len(page.Applications) != 1 ||
		page.Applications[0].State != applications.ConnectionStateTurnedOff {
		t.Fatalf("after Turn off: %+v", page)
	}
	if page := run.d.observeConnections(t.Context(), run.panel, "", 0, func() error { return os.ErrPermission }); page.Outcome != applications.OutcomeForbidden {
		t.Fatalf("a caller other than the Panel: %+v", page)
	}
	receiver := &applicationsOperatorReceiver{host: &applicationsHost{directory: run.d}}
	if out, err := receiver.ObserveConnections("", 0); err != nil || out.Outcome != applications.OutcomeForbidden {
		t.Fatalf("ObserveConnections without a Panel call: %+v %v", out, err)
	}
}

// An account with 300 apps reads every one of them in the one snapshot:
// the 64 the registry holds, and 236 the person turned off earlier.
func TestObserveConnectionsListsThreeHundredApps(t *testing.T) {
	run := newRemovalRun(t)
	for i := range 64 {
		name := fmt.Sprintf("app%03d", i)
		if out := run.register(name, name); out.Outcome != wire.ApplicationOutcomeApplied {
			t.Fatalf("register %s: %+v", name, out)
		}
	}
	err := run.d.v3.editRemovals(t.Context(), func(r *applicationRemovals) error {
		for i := 64; i < 300; i++ {
			name := fmt.Sprintf("app%03d", i)
			r.Removals = append(r.Removals, applicationRemoval{Application: name, Title: name, Revision: "r" + name, RemovedAt: time.Now()})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	cursor, snapshot := "", ""
	for pages := 0; ; pages++ {
		page := run.d.observeConnections(t.Context(), run.panel, cursor, 0, func() error { return nil })
		if page.Outcome != applications.OutcomePage || len(page.Applications) > connectionsPageSize || (snapshot != "" && page.Cursor != snapshot) {
			t.Fatalf("page %d: %s with %d apps, cursor %q", pages, page.Outcome, len(page.Applications), page.Cursor)
		}
		if raw := applications.EncodeApplicationConnectionPage(&page); len(raw) == 0 {
			t.Fatal("the page does not encode")
		}
		snapshot = page.Cursor
		for _, a := range page.Applications {
			names = append(names, a.Application)
		}
		if page.Next == "" {
			break
		}
		cursor = page.Next
	}
	if len(names) != 300 {
		t.Fatalf("300 apps read as %d", len(names))
	}
	for i, name := range names {
		if name != fmt.Sprintf("app%03d", i) {
			t.Fatalf("app %d reads %s", i, name)
		}
	}
}

// The Apps page read is paged: 64 registrations and 10 removal records read
// as two pages, all 74 in name order. A next cursor of a snapshot that has
// changed answers the new snapshot's first page.
func TestAppsPageShowsMoreAppsThanOnePage(t *testing.T) {
	run := newRemovalRun(t)
	for i := range 64 {
		name := fmt.Sprintf("app%03d", i)
		if out := run.register(name, name); out.Outcome != wire.ApplicationOutcomeApplied {
			t.Fatalf("register %s: %+v", name, out)
		}
	}
	err := run.d.v3.editRemovals(t.Context(), func(r *applicationRemovals) error {
		for i := 64; i < 74; i++ {
			name := fmt.Sprintf("app%03d", i)
			r.Removals = append(r.Removals, applicationRemoval{Application: name, Title: name, Revision: "r" + name, RemovedAt: time.Now()})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	allow := func() error { return nil }
	first := run.d.observeConnections(t.Context(), run.panel, "", 0, allow)
	if len(first.Applications) != 64 || first.Next == "" {
		t.Fatalf("first page %d apps, next %q", len(first.Applications), first.Next)
	}
	second := run.d.observeConnections(t.Context(), run.panel, first.Next, 30000, allow)
	if len(second.Applications) != 10 || second.Next != "" || second.Cursor != first.Cursor || second.Applications[0].Application != "app064" {
		t.Fatalf("second page %+v", second)
	}
	if err := run.d.v3.editRemovals(t.Context(), func(r *applicationRemovals) error {
		r.Removals = r.Removals[:9]
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	changed := run.d.observeConnections(t.Context(), run.panel, first.Next, 30000, allow)
	if changed.Cursor == first.Cursor || len(changed.Applications) != 64 || changed.Applications[0].Application != "app000" || changed.Next == "" {
		t.Fatalf("a next cursor of a changed snapshot: cursor %q, %d apps", changed.Cursor, len(changed.Applications))
	}
}

// A connection that failed once reads connected after a later check of the
// app's settings finds them starting its helper.
func TestAConnectedCheckEndsAnEarlierFailure(t *testing.T) {
	run := newRemovalRun(t)
	panel := func() error { return nil }
	if out := run.register("comfyui", "ComfyUI"); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("register: %+v", out)
	}
	run.d.connections.update("comfyui", func(r *appConnection) { r.Failure = "Couldn't update OpenAbstractions for ComfyUI." })
	run.d.connections.update("comfyui", func(r *appConnection) { r.apply(hostFacts{Installed: true, Connected: true}) })
	if a := run.d.observeConnections(t.Context(), run.panel, "", 0, panel).Applications[0]; a.State != applications.ConnectionStateConnected || a.Reason != "" {
		t.Fatalf("after a check that reads connected: %+v", a)
	}
}
