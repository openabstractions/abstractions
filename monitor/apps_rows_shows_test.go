package main

import (
	"context"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
)

// appConnectionShown waits on the runtime's next snapshot until one holds
// the app, and answers that snapshot.
func TestTheRowsWaitUntilTheRuntimeShowsTheApp(t *testing.T) {
	saved := appStatesObserver
	t.Cleanup(func() { appStatesObserver = saved })
	snapshots := [][]applications.ApplicationConnection{{}, {{Application: "other", Title: "Other"}}, {{Application: "example", Title: "Example"}}}
	asked := 0
	appStatesObserver = func(context.Context) (observeAppStates, error) {
		return func(cursor string, waitMs int64) (applications.ApplicationConnectionPage, error) {
			if asked > 0 && waitMs == 0 {
				t.Errorf("read %d after a snapshot without the app does not wait", asked)
			}
			rows := snapshots[min(asked, len(snapshots)-1)]
			asked++
			return applications.ApplicationConnectionPage{Outcome: applications.OutcomePage, Cursor: string(rune('a' + asked)), Applications: rows}, nil
		}, nil
	}
	rows, err := appConnectionShown(t.Context(), "example")
	if err != nil || len(rows) != 1 || rows[0].Application != "example" || asked != 3 {
		t.Fatalf("the wait answered %+v %v after %d reads", rows, err, asked)
	}
}
