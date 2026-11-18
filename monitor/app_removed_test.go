package main

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
)

type removedOperatorFixture struct {
	damaged   bool
	removals  []applications.Removal
	connected []string
}

func (f *removedOperatorFixture) RemovalsForPerson(context.Context, string) (applications.RemovalPage, error) {
	if f.damaged {
		return applications.RemovalPage{Outcome: applications.OutcomeUnavailable, Reason: "damaged"}, nil
	}
	return applications.RemovalPage{Outcome: applications.OutcomePage, Removals: f.removals}, nil
}

func (f *removedOperatorFixture) ConnectRemoval(_ context.Context, name, revision string) (applications.ConnectResult, error) {
	f.connected = append(f.connected, name)
	f.removals, f.damaged = nil, false
	return applications.ConnectResult{Outcome: applications.ConnectOutcomeApplied}, nil
}

// TestAppsRemovedRowsConnectAndClear lists a removed app under Removed, and
// its Connect clears the removal through operator@1 Connect. Damaged records
// read as one line whose Clear sends the same Connect.
func TestAppsRemovedRowsConnectAndClear(t *testing.T) {
	_, p := appPagePanel(t, true)
	f := &removedOperatorFixture{removals: []applications.Removal{{Application: "comfyui", Title: "ComfyUI", Revision: "r1"}}}
	saved := appRemovedOperator
	appRemovedOperator = func(*servicePanel, context.Context) (removedAppsOperator, error) { return f, nil }
	t.Cleanup(func() { appRemovedOperator = saved })
	var page removedAppsPage
	if err := json.Unmarshal(appPageRead(t, p, "/apps/removed").Body.Bytes(), &page); err != nil || len(page.Entries) != 1 || page.Entries[0].Revision != "r1" || page.Damaged {
		t.Fatalf("removed: %+v %v", page, err)
	}
	if rec := appPagePost(t, p, "/apps/removed/connect", `{"name":"comfyui","revision":"r1"}`); rec.Code != 200 || len(f.connected) != 1 || f.connected[0] != "comfyui" {
		t.Fatalf("connect: %d %s", rec.Code, rec.Body)
	}
	f.damaged = true
	if err := json.Unmarshal(appPageRead(t, p, "/apps/removed").Body.Bytes(), &page); err != nil || !page.Damaged || len(page.Entries) != 0 {
		t.Fatalf("damaged: %+v %v", page, err)
	}
	if rec := appPagePost(t, p, "/apps/removed/clear", `{}`); rec.Code != 200 || f.damaged || f.connected[1] != removedRecordsName {
		t.Fatalf("clear: %d %s", rec.Code, rec.Body)
	}
}

// TestAppsRemovedClearNameIsNoAppName keeps Clear's Connect name outside the
// app-name grammar. A registration of that name would take Clear's Connect,
// and damaged removal records would then stay.
func TestAppsRemovedClearNameIsNoAppName(t *testing.T) {
	if validApplicationName(removedRecordsName) {
		t.Fatalf("%q is an app name", removedRecordsName)
	}
}
