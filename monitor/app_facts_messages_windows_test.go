package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	logwire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
)

// The app page's Recent activity reads the app's newest message from the
// message history the Activity page reads: a message the app sent names its
// receiver by title, and another app's messages are left out.
func TestAppFactsNameTheNewestMessage(t *testing.T) {
	apps, p := appPagePanel(t, false)
	dir := t.TempDir()
	mine, peer, other := filepath.Join(dir, "example.exe"), filepath.Join(dir, "peer.exe"), filepath.Join(dir, "other.exe")
	for _, program := range []string{mine, peer, other} {
		if err := os.WriteFile(program, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	apps.entries[0].Descriptor.Program = mine
	apps.entries = append(apps.entries, fwire.ApplicationEntry{Descriptor: fwire.ApplicationDescriptor{Name: "peer", Program: peer, Title: "Peer"}, Scope: fwire.ScopeLocal})
	now := time.Now()
	message := func(from, to string, at time.Time) logwire.Record {
		return logwire.Record{Msg: "Application message", Attrs: map[string]string{"oa_message": "1", "message_id": "m", "kind": "note",
			"accepted_at": strconv.FormatInt(at.UnixMilli(), 10), "from_program": from, "to_program": to}}
	}
	saved := messageActivityHistory
	t.Cleanup(func() { messageActivityHistory = saved })
	messageActivityHistory = func(context.Context) (messageHistoryReader, logwire.ApplicationLogTarget, error) {
		return &messageHistoryFake{page: logwire.ApplicationLogPage{Outcome: logwire.HistoryPageOutcomePage, AtEnd: true, Records: []logwire.Record{
			message(peer, mine, now.Add(-time.Hour)), message(mine, peer, now.Add(-time.Minute)), message(other, peer, now),
		}}}, logwire.ApplicationLogTarget{Selection: logwire.ApplicationLogSelectionOneApp, Program: "native-runtime"}, nil
	}
	rec := appPageRead(t, p, "/app/example/facts")
	var facts appFacts
	if err := json.Unmarshal(rec.Body.Bytes(), &facts); err != nil {
		t.Fatal(err, rec.Body.String())
	}
	if len(facts.Messages) != 1 || facts.Messages[0].Label != "Sent a message to Peer" || facts.Messages[0].UnixMs != now.Add(-time.Minute).UnixMilli() {
		t.Fatalf("messages: %+v", facts.Messages)
	}
}
