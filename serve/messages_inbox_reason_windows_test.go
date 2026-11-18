//go:build windows

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	identity "github.com/openabstractions/abstraction-identity"
)

// An inbox open answers its reason word: a caller whose session lookup fails
// this time answers unavailable with unread:caller_session, and a caller of
// another account answers forbidden with caller:another_account, and an app
// with no enrollment in this account answers forbidden with app:not_turned_on.
// An app whose enrollment refuses the caller for another cause answers no
// reason word.
func TestInboxOpenAnswersTheReason(t *testing.T) {
	run, _ := messages1608Fixture(t)
	call, _ := messages1608Call(t)
	instance := messages1608Presence(t, run, call, "", "ctx")
	receiver := &messagesReceiver{ctx: run.ctx, host: &applicationsHost{}}
	answer := func() msg.InboxChange {
		t.Helper()
		change, err := receiver.inboxChange(run.d.openNativeInbox(run.ctx, call, instance, "ctx", "ready"))
		if err != nil {
			t.Fatal(err)
		}
		return change
	}
	if got := answer(); got.Outcome != msg.OutcomeOpened || got.Reason != "" {
		t.Fatalf("the enrolled caller got %v %q", got.Outcome, got.Reason)
	}
	saved := applicationSessionOf
	applicationSessionOf = func(*identity.Peer) (string, applicationSessionState) { return "", sessionUnreadCaller }
	got := answer()
	applicationSessionOf = saved
	if got.Outcome != msg.OutcomeUnavailable || got.Reason != "unread:caller_session" {
		t.Fatalf("a failed session lookup answered %v %q", got.Outcome, got.Reason)
	}
	run.d.mu.Lock()
	owner := run.d.owner
	run.d.owner = "another-account"
	run.d.mu.Unlock()
	got = answer()
	run.d.mu.Lock()
	run.d.owner = owner
	run.d.mu.Unlock()
	if got.Outcome != msg.OutcomeForbidden || got.Reason != callerAnotherAccount {
		t.Fatalf("another account answered %v %q", got.Outcome, got.Reason)
	}
	// An enrollment that does not admit this caller is no reason word: the
	// app is turned on.
	path := filepath.Join(run.d.dir, registrationEnrollmentFile)
	kept, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	enrolled := map[string]registrationEnrollment{}
	if err := json.Unmarshal(kept, &enrolled); err != nil || len(enrolled) == 0 {
		t.Fatal("no enrollment to change", err)
	}
	for name, e := range enrolled {
		e.Binding = strings.Repeat("0", len(e.Binding))
		enrolled[name] = e
	}
	changed, err := json.Marshal(enrolled)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, changed, 0o600); err != nil {
		t.Fatal(err)
	}
	run.d.agentAdmissionChangedElsewhere()
	if got := answer(); got.Outcome != msg.OutcomeForbidden || got.Reason != "" {
		t.Fatalf("an enrolled app refused for another cause answered %v %q", got.Outcome, got.Reason)
	}
	// An enrollment of another account leaves the app not turned on in
	// this one.
	for name, e := range enrolled {
		e.Account = "another-account"
		enrolled[name] = e
	}
	if changed, err = json.Marshal(enrolled); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, changed, 0o600); err != nil {
		t.Fatal(err)
	}
	run.d.agentAdmissionChangedElsewhere()
	if got := answer(); got.Outcome != msg.OutcomeForbidden || got.Reason != appNotTurnedOn {
		t.Fatalf("an enrollment of another account answered %v %q", got.Outcome, got.Reason)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	run.d.agentAdmissionChangedElsewhere()
	if got := answer(); got.Outcome != msg.OutcomeForbidden || got.Reason != appNotTurnedOn {
		t.Fatalf("an app not turned on answered %v %q", got.Outcome, got.Reason)
	}
}
