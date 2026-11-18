package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	awire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	"github.com/openabstractions/abstraction-identity/listen"
)

// One notification and notifier row the book cannot read is dropped with a
// log line; the runtime starts and keeps the rest.
func TestBookWithOneUnreadableNotifierRowLoads(t *testing.T) {
	options, _ := isolatedRuntime(t)
	start := func() *runtimeAsks {
		t.Helper()
		policy, err := composeRights(options)
		closeRightsAtCleanup(t, policy)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(policy.close)
		questions, err := composeOpenAsks(t, options, policy, func(error) {})
		if err != nil {
			t.Fatalf("the runtime did not start: %v", err)
		}
		return questions
	}
	a := start()
	folder := t.TempDir()
	programs := []string{filepath.Join(folder, "damaged-poster.exe"), filepath.Join(folder, "kept-poster.exe")}
	for i, program := range programs {
		until := time.Now().Add(notesKeptFor).UnixMilli()
		q := awire.NotificationRequest{RequestRef: awire.RequestRef{Key: "note-" + string(rune('a'+i)), ReplayUntilMs: until}, Title: "Note", Body: "Body",
			Delivery: awire.NotificationDeliveryNow, ExpiresMs: until, Actions: []awire.NotificationAction{}}
		if result, _, err := a.book.PostNotificationFrom(a.scope, program, q, listen.Seen{Why: "test"}, asks.Publisher{}, func() error { return nil }); err != nil || result.Outcome != awire.NotificationOutcomePosted {
			t.Fatal(result, err)
		}
	}
	state, err := credentialsState(options)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(state, "asks", asks.BookFileName)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	quoted, _ := json.Marshal(programs[0])
	damaged := strings.ReplaceAll(string(raw), string(quoted), `"not a program"`)
	if damaged == string(raw) {
		t.Fatal("the fixture did not damage the row")
	}
	if err := os.WriteFile(path, []byte(damaged), 0o600); err != nil {
		t.Fatal(err)
	}

	a = start()
	counts, _, err := a.book.NotifierCounts()
	if err != nil {
		t.Fatal(err)
	}
	if len(counts) != 1 || counts[0].Program != programs[1] {
		t.Fatalf("notifier rows after the start: %+v", counts)
	}
	rows, _, err := a.book.NotificationHistory()
	if err != nil || len(rows) != 1 || rows[0].Program != programs[1] {
		t.Fatalf("notifications after the start: %+v %v", rows, err)
	}
	// The start saves the book without the unreadable rows, so they are
	// dropped, and logged, once.
	saved, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(saved), `"not a program"`) {
		t.Fatal("the unreadable rows are still in the saved book; every start would drop and log them again")
	}
}

// notesKeptFor is how long the test's notes stay replayable: long past any
// test run, so none expires while the book is read again.
const notesKeptFor = time.Hour
