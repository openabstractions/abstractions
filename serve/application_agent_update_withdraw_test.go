package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	askwire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
)

// At start the runtime withdraws its own "Connections updated" notification
// when the update's Undo can no longer be served, as with a recorded
// companion declaration this release no longer reads; the next start finds it
// withdrawn and changes nothing. An update whose Undo still works keeps its
// notification.
func TestStartWithdrawsAnUndoItCannotServe(t *testing.T) {
	for _, served := range []bool{false, true} {
		run, request := agentMaintenanceFixture(t)
		producer := run.d.agentCompanionProducer.(*agentCompanionFixture)
		prepared := run.d.prepareAgentUpdate(run.ctx, run.f.panel, request)
		publishAgentUpdateFixture(t, request)
		producer.current = true
		if r := run.d.commitAgentUpdate(run.ctx, run.f.panel, prepared.Intent); r.Phase == nil || *r.Phase != applications.AgentUpdatePhaseReady {
			t.Fatal(r)
		}
		if !served {
			path := filepath.Join(run.d.dir, selfRegisteredFile)
			body, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			marks := map[string]selfMark{}
			if err := decodeApplicationSelfMarks(body, &marks); err != nil {
				t.Fatal(err)
			}
			anchor := prepared.StagedImages[0].Application
			mark := marks[anchor]
			agent := *mark.Agent
			update := *agent.Update
			update.Members = append([]agentUpdateCapture(nil), update.Members...)
			update.Members[0].CompanionsBefore = json.RawMessage(`["unread"]`)
			agent.Update = &update
			mark.Agent = &agent
			marks[anchor] = mark
			if body, err = json.Marshal(marks); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, body, 0600); err != nil {
				t.Fatal(err)
			}
		}
		notices, _, err := run.f.a.book.NotificationHistory()
		if err != nil || len(notices) != 1 || notices[0].State != askwire.NotificationStatePosted || len(notices[0].Request.Actions) != 1 {
			t.Fatal(notices, err)
		}
		for range 2 {
			run.f.a.keepAgentEnrollments(run.ctx, run.d)
			notices, _, err = run.f.a.book.NotificationHistory()
			want := askwire.NotificationStateWithdrawn
			if served {
				want = askwire.NotificationStatePosted
			}
			if err != nil || len(notices) != 1 || notices[0].State != want {
				t.Fatalf("served %v: notification %+v, %v; want %v", served, notices, err, want)
			}
		}
	}
}
