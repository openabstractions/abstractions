package main

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	askwire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-identity/listen"
)

// A helper update committed by 0.9.0 left an Undo on its "Connections
// updated" notification. The real start withdraws it and leaves every
// enrollment, rights record and registration byte-equal; an Undo request
// answers unavailable, and a new update posts its notice without an Undo.
func TestWindowsStartWithdrawsHelperUndoAndKeepsEveryAllow(t *testing.T) {
	run, request := agentMaintenanceFixture(t)
	prepared := run.d.prepareAgentUpdate(run.ctx, run.f.panel, request)
	publishAgentUpdateFixture(t, request)
	if r := run.d.commitAgentUpdate(run.ctx, run.f.panel, prepared.Intent); r.Phase == nil || *r.Phase != applications.AgentUpdatePhaseReady {
		t.Fatal(r)
	}
	notices, _, err := run.f.a.book.NotificationHistory()
	if err != nil || len(notices) != 1 || len(notices[0].Request.Actions) != 0 {
		t.Fatalf("a new update offers an Undo: %+v (%v)", notices, err)
	}
	if got := run.d.prepareAgentUpdate(run.ctx, run.f.panel, applications.AgentUpdateRequest{UndoOf: prepared.Intent}); got.Outcome != applications.OutcomeUnavailable {
		t.Fatalf("undo_of: %+v", got)
	}

	// The 0.9.0 record: the same committed update under its own key, with
	// the Undo its notice carried.
	legacy, err := applicationToken()
	if err != nil {
		t.Fatal(err)
	}
	editMarks(t, run, func(marks map[string]selfMark) {
		for name, mark := range marks {
			if mark.Agent == nil {
				continue
			}
			a := *mark.Agent
			if a.UpdateReservation == prepared.Intent {
				a.UpdateReservation = legacy
			}
			if a.Update != nil && a.Update.ID == prepared.Intent {
				u := *a.Update
				u.ID = legacy
				a.Update = &u
			}
			mark.Agent = &a
			marks[name] = mark
		}
	})
	update := run.d.unconfirmed[prepared.StagedImages[0].Application].Agent.Update
	ref, err := agentUpdateNotificationReference(update)
	if err != nil {
		t.Fatal(err)
	}
	a := run.f.a
	q := askwire.NotificationRequest{RequestRef: ref, Title: "Connections updated", Body: "Restart to finish.", Tag: ref.Key, Delivery: askwire.NotificationDeliveryNow, ExpiresMs: ref.ReplayUntilMs, Actions: []askwire.NotificationAction{{ID: "undo", Title: "Undo", Activation: askwire.NotificationActivationApp}}}
	if posted, _, err := a.book.PostNotificationFrom(a.scope, a.rights.self().Program, q, listen.Seen{}, asks.Publisher{}, func() error { return nil }); err != nil || posted.Outcome != askwire.NotificationOutcomePosted {
		t.Fatal(posted, err)
	}
	marks, _ := json.Marshal(run.d.unconfirmed)
	state := stateFiles(t, run.state)

	for range 2 {
		run.restart(t)
		notices, _, err = run.f.a.book.NotificationHistory()
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range notices {
			if n.Request.RequestRef.Key == ref.Key && n.State != askwire.NotificationStateWithdrawn {
				t.Fatalf("the 0.9.0 Undo stays: %+v", n)
			}
		}
		if after, _ := json.Marshal(run.d.unconfirmed); !bytes.Equal(after, marks) {
			t.Fatalf("enrollments changed:\n%s\n%s", marks, after)
		}
		if after := stateFiles(t, run.state); len(after) != len(state) {
			t.Fatalf("state files %d, want %d", len(after), len(state))
		} else {
			for name, body := range state {
				if !bytes.Equal(after[name], body) {
					t.Fatalf("%s changed", name)
				}
			}
		}
	}
}

func stateFiles(t *testing.T, root string) map[string][]byte {
	t.Helper()
	files := map[string][]byte{}
	err := filepath.WalkDir(root, func(path string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		body, err := os.ReadFile(path)
		files[path] = body
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}
