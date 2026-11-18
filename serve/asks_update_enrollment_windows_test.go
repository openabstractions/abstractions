//go:build windows

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	awire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstraction-identity/listen"
)

// An enrolled agent app whose Book also holds a notifier row stays enrolled
// through the update, and its chat's inbox opens: from the Book an earlier
// version wrote (.4 form), and from the empty Book .5 to .18 left after a
// refused import.
func TestUpdateKeepsAnEnrolledAgentWithANotifier(t *testing.T) {
	for _, form := range []string{"preview.4", "preview.18"} {
		t.Run(form, func(t *testing.T) {
			run, _ := messages1608Fixture(t)
			// The notification outlives the test.
			const noteLife = time.Hour
			until := time.Now().Add(noteLife).UnixMilli()
			q := awire.NotificationRequest{RequestRef: awire.RequestRef{Key: "note", ReplayUntilMs: until}, Title: "Note", Body: "Body",
				Delivery: awire.NotificationDeliveryNow, ExpiresMs: until, Actions: []awire.NotificationAction{}}
			if result, _, err := run.f.a.book.PostNotificationFrom(run.f.a.scope, filepath.Join(t.TempDir(), "poster.exe"), q, listen.Seen{Why: "test"}, asks.Publisher{}, func() error { return nil }); err != nil || result.Outcome != awire.NotificationOutcomePosted {
				t.Fatal(result, err)
			}
			raw, err := os.ReadFile(run.f.bookPath)
			if err != nil {
				t.Fatal(err)
			}
			// The Book as the earlier version keeps it, in its own profile.
			previous := strings.Replace(importedField.ReplaceAllString(string(raw), ""), `"profile":"`+asks.ApplicationProfile+`"`, `"profile":"asks-application@13"`, 1)
			dir := t.TempDir()
			resetWrite(t, filepath.Join(dir, asks.PreviousBookFileName), previous)
			// As the runtime's start does once the rights are configured.
			policy := run.f.a.rights.policy
			if err := policy.EnableRevisionDecisions(rightsRevisionLabel(policy.BoxOwnApplications())); err != nil {
				t.Fatal(err)
			}
			if form == "preview.18" {
				epoch, err := run.f.a.rights.policy.DecisionEpochContext(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				resetWrite(t, filepath.Join(dir, asks.BookFileName), `{"asks":[],"profile":"asks-application@14","imported":`+markJSON(t, []byte(previous), epoch)+`}`)
			}
			// The runtime's start of the Book: it opens, is compared with
			// the rights state, and the runtime's questions read it.
			book, err := asks.OpenApplicationBook(dir)
			if err != nil {
				t.Fatal(err)
			}
			if err := keepOpenQuestions(book); err != nil {
				t.Fatal(err)
			}
			run.f.a.book = book
			run.f.a.bindRetryMarks(t.Context(), run.d)
			run.f.a.openAfterRights(t.Context(), run.f.a.rights.policy, false)
			if err := run.f.a.withdrawStale(); err != nil {
				t.Fatal(err)
			}
			if got := run.d.readAgentEnrollment(run.ctx, run.f.panel, "native-agent"); got.Enrollment == nil || got.Enrollment.State != applications.AgentEnrollmentStateEnrolled {
				state := applications.AgentEnrollmentState(0)
				if got.Enrollment != nil {
					state = got.Enrollment.State
				}
				t.Fatalf("the enrollment after the update: %v, state %v", got.Outcome, state)
			}
			call, _ := messages1608Call(t)
			instance := messages1608Presence(t, run, call, "", "ctx")
			receiver := &messagesReceiver{ctx: run.ctx, host: &applicationsHost{}}
			change, err := receiver.inboxChange(run.d.openNativeInbox(run.ctx, call, instance, "ctx", "ready"))
			if err != nil || change.Outcome != msg.OutcomeOpened {
				t.Fatalf("the chat inbox after the update: %v %q %v", change.Outcome, change.Reason, err)
			}
		})
	}
}
