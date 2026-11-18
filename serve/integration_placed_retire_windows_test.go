package main

import (
	"context"
	"os"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations/releases"
)

// enrolledOn makes the placed-copy retirement read the enrollment as naming
// *program, and restores the retirement at the test's end.
func enrolledOn(t *testing.T, program *string) {
	saved, savedServes := retirePlaced, placedServes
	t.Cleanup(func() { retirePlaced, placedServes = saved, savedServes })
	enrolled := func(context.Context, string) (string, bool, error) { return *program, true, nil }
	retirePlaced = func(ctx context.Context, app string, _ releases.EnrolledFunc) error {
		return releases.RetirePlaced(ctx, app, enrolled)
	}
	placedServes = func(ctx context.Context, app string, _ releases.EnrolledFunc) bool {
		return releases.PlacedServes(ctx, app, enrolled)
	}
}

func copyStays(t *testing.T, path, when string) {
	t.Helper()
	if _, err := os.Lstat(path); err != nil {
		t.Fatalf("%s: the placed copy moved: %v", when, err)
	}
}

// An app connected through a helper copy an earlier core placed: after the
// installed integration registers, the check connects the app's settings to
// the installed helper with no question. The copy moves aside only once the
// settings start the installed helper and the enrollment names it too.
func TestPlacedCopyMovesAsideAfterTheConnect(t *testing.T) {
	run, host, stand := connectAppRun(t, "")
	path := placeEarlierCopy(t, "codex")
	stand.settings = path
	enrolled := path
	enrolledOn(t, &enrolled)

	host.checkApp(t.Context(), run.d.owner, "oa-codex-integration")
	if stand.updates != 1 || stand.settings != stand.helper {
		t.Fatalf("the check did not connect the installed helper: %d updates, settings %s", stand.updates, stand.settings)
	}
	copyStays(t, path, "while the enrollment names the copy")

	enrolled = stand.helper
	host.checkApp(t.Context(), run.d.owner, "oa-codex-integration")
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("the copy nothing starts stays: %v", err)
	}
	if row := connectionRowOf(t, run); row.State != applications.ConnectionStateConnected {
		t.Fatalf("row after the move: %+v", row)
	}
}

// A connect that fails keeps the copy and the settings that start it, and
// the row stays connected while the copy serves the app. The next check
// connects and moves the copy aside. Without a copy that serves, the row
// names the problem.
func TestFailedConnectKeepsThePlacedCopy(t *testing.T) {
	run, host, stand := connectAppRun(t, "")
	path := placeEarlierCopy(t, "codex")
	stand.settings = path
	enrolled := path
	enrolledOn(t, &enrolled)

	host.integrationCalls = &stuckIntegration{stand}
	host.checkApp(t.Context(), run.d.owner, "oa-codex-integration")
	if stand.settings != path {
		t.Fatalf("a failed connect changed the settings to %s", stand.settings)
	}
	copyStays(t, path, "after a failed connect")
	if row := connectionRowOf(t, run); row.State != applications.ConnectionStateCouldntCheck || row.Reason == "" {
		t.Fatalf("a failed connect over a working copy shows %+v", row)
	}

	enrolled = `C:\elsewhere\oa-codex-integration.exe`
	host.checkApp(t.Context(), run.d.owner, "oa-codex-integration")
	if row := connectionRowOf(t, run); row.State == applications.ConnectionStateConnected {
		t.Fatalf("a failed connect with no working copy reads connected: %+v", row)
	}

	host.integrationCalls = stand
	host.checkApp(t.Context(), run.d.owner, "oa-codex-integration")
	if _, err := os.Lstat(path); !os.IsNotExist(err) || stand.settings != stand.helper {
		t.Fatalf("the next check: copy %v, settings %s", err, stand.settings)
	}
}

// Settings that cannot be read count as still starting the copy.
func TestUnreadSettingsKeepThePlacedCopy(t *testing.T) {
	run, host, stand := connectAppRun(t, "")
	path := placeEarlierCopy(t, "codex")
	enrolled := stand.helper
	enrolledOn(t, &enrolled)
	stand.silent = true
	host.checkApp(t.Context(), run.d.owner, "oa-codex-integration")
	copyStays(t, path, "with unread settings")
}

// A Turn off stays: the check neither connects nor moves the copy.
func TestTurnedOffKeepsThePlacedCopy(t *testing.T) {
	run, host, stand := connectAppRun(t, "")
	path := placeEarlierCopy(t, "codex")
	stand.settings = path
	enrolled := stand.helper
	enrolledOn(t, &enrolled)
	if out := run.removeForPerson("oa-codex-integration"); out.Outcome != applications.OutcomeApplied {
		t.Fatalf("turn off: %+v", out)
	}
	host.checkApp(t.Context(), run.d.owner, "oa-codex-integration")
	if stand.updates != 0 {
		t.Fatalf("a turned-off app was connected: %d updates", stand.updates)
	}
	copyStays(t, path, "after a Turn off")
}

// The runtime's own enrollment read names no program for a name without a
// registration, and the copy moves aside.
func TestPlacedEnrollmentOfAnUnknownName(t *testing.T) {
	run := newRemovalRun(t)
	program, enrolled, err := run.d.placedEnrollment(t.Context(), "oa-nobody-integration")
	if program != "" || enrolled || err != nil {
		t.Fatalf("an unknown name read as %q %v %v", program, enrolled, err)
	}
}
