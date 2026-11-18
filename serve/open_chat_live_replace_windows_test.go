//go:build windows

package main

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// liveReplace is an enrolled app whose helper holds a chat while the runtime
// runs, with a partner app that sends to that chat.
type liveReplace struct {
	m        *movedHelperRun
	chat     string
	instance string
	partner  *msg.MessagesClient
	from     string
	asked    atomic.Int32
	helper   struct {
		apps     func() (string, msg.Outcome)
		messages *msg.MessagesClient
	}
}

func newLiveReplace(t *testing.T) *liveReplace {
	t.Helper()
	l := &liveReplace{m: newMovedHelperRun(t), chat: "chat-live-replace"}
	l.m.run.f.a.rights.firstUse = func(context.Context, rights.Subject, func() asks.Publisher, string, string) string {
		l.asked.Add(1)
		return "pending"
	}
	apps, messages := l.m.helper(t, l.m.program)
	l.helper.messages = messages
	l.helper.apps = func() (string, msg.Outcome) { return movedHelperOpen(t, apps, messages, l.chat) }
	l.partner, l.from = l.m.partner(t, l.chat)
	instance, outcome := l.helper.apps()
	if outcome != msg.OutcomeOpened {
		t.Fatalf("the helper's inbox: %v", outcome)
	}
	l.instance = instance
	return l
}

// moveAside moves the running helper's file away as the package does first;
// no file stands at the place until place runs. The runtime's enrollment
// pass runs in between.
func (l *liveReplace) moveAside(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile(l.m.program)
	if err != nil {
		t.Fatal(err)
	}
	if err := movedHelperRename(t, l.m.program, l.m.program+".aside"); err != nil {
		t.Fatal(err)
	}
	if err := l.m.run.d.awaitNativeInboxEnrollment(t.Context()); err != nil {
		t.Fatal(err)
	}
	return data
}

// place writes the new image at the place and lets the enrollment follow it.
func (l *liveReplace) place(t *testing.T, data []byte) {
	t.Helper()
	if err := os.WriteFile(l.m.program, append(data, " updated"...), 0o700); err != nil {
		t.Fatal(err)
	}
	move, ok := (&runtimeProviders{installation: filepath.Join(filepath.Dir(l.m.program), installationDeclarationsDir)}).installMove()
	if !ok {
		t.Fatal("no repair rule")
	}
	l.m.run.d.repairMovedEnrollments(l.m.run.ctx, move, func(err error) { t.Log(err) })
}

func (l *liveReplace) send(t *testing.T, key string) string {
	t.Helper()
	expires := time.Now().Add(exampleMessageLifetime).UnixMilli()
	return l.sendBy(t, key, expires, expires)
}

// sendBy sends a question with its own answer_by and expiry and returns
// its message ID.
func (l *liveReplace) sendBy(t *testing.T, key string, answerBy, expires int64) string {
	t.Helper()
	q := msg.SendRequest{To: "app:native-agent", Context: l.chat, Kind: msg.KindQuestion, Subject: "Question", Body: "waits for the open chat", IdempotencyKey: key, ExpiresUnixMs: expires, AnswerByUnixMs: answerBy}
	sent, err := l.partner.Send(l.from, l.chat, q)
	if err != nil || sent.Outcome != msg.OutcomeSent {
		t.Fatalf("partner question: %+v %v", sent, err)
	}
	return sent.MessageID
}

// awaitEnded waits until the message is undelivered or its task ended, and
// returns its record and state.
func (l *liveReplace) awaitEnded(t *testing.T, id string) (*messageRecord, messageState) {
	t.Helper()
	var record *messageRecord
	var state messageState
	store := l.m.host.messages
	eventuallyInTest(t, "the waiting question's end", func() bool {
		store.progress.publish(true, false)
		r, key, err := store.readByID(t.Context(), id)
		if err != nil || r == nil {
			return false
		}
		s, err := store.currentState(t.Context(), key, r)
		if err != nil || r.Delivery == nil && !messageTerminal(s.TaskState) {
			return false
		}
		record, state = r, s
		return true
	})
	return record, state
}

// readmitFinds re-admits the helper from the placed file and reads its chat:
// the question is not delivered as open and nobody was asked. A question
// that failed may be listed with its failed state.
func (l *liveReplace) readmitFinds(t *testing.T, data []byte) {
	t.Helper()
	l.place(t, data)
	instance, outcome := l.helper.apps()
	if outcome != msg.OutcomeOpened {
		t.Fatalf("the moved helper's inbox: %v", outcome)
	}
	page, err := l.helper.messages.Wait(instance, l.chat, msg.ViewBody, "", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range page.Messages {
		if m.Header.TaskState == nil || *m.Header.TaskState != msg.TaskStateFailed {
			t.Fatalf("the moved helper's wait after the question ended: %+v", page)
		}
	}
	if n := l.asked.Load(); n != 0 {
		t.Fatalf("the runtime asked %d times", n)
	}
}

// A question waits while its receiver's enrollment follows a replaced file.
// Its answer_by passes meanwhile: the question ends then, and the helper
// that re-admits later does not get it.
func TestLiveReplaceAnswerByEndsFollowingQuestion(t *testing.T) {
	l := newLiveReplace(t)
	now := time.Now()
	id := l.sendBy(t, "answer-by-question", now.Add(time.Hour).UnixMilli(), now.Add(3*time.Hour).UnixMilli())
	data := l.moveAside(t)
	l.m.later.Store(int64(2 * time.Hour))
	if _, state := l.awaitEnded(t, id); state.TaskState != msg.TaskStateFailed {
		t.Fatalf("the question past its answer_by ended as %+v", state)
	}
	l.readmitFinds(t, data)
}

// The app is turned off while a question waits for its enrollment to
// follow a replaced file: the question ends as its receiver removed.
func TestLiveReplaceTurnOffRefusesFollowingQuestion(t *testing.T) {
	l := newLiveReplace(t)
	id := l.send(t, "turn-off-question")
	l.moveAside(t)
	agent1478Set(t, l.m.run, "native-agent", agentMoveMark(t, l.m.run, "native-agent").RegistrationRevision, false)
	if record, _ := l.awaitEnded(t, id); record.Delivery == nil || record.Delivery.Reason != msg.UndeliveredReasonReceiverRemoved {
		t.Fatalf("the question of an app turned off ended as %+v", record.Delivery)
	}
	if n := l.asked.Load(); n != 0 {
		t.Fatalf("the runtime asked %d times", n)
	}
}

// The sender's permission is taken back while its question waits for the
// receiver's enrollment to follow: the question is refused, and the helper
// that re-admits does not get it.
func TestLiveReplaceRevokedPermissionRefusesFollowingQuestion(t *testing.T) {
	l := newLiveReplace(t)
	id := l.send(t, "revoked-question")
	data := l.moveAside(t)
	policy := l.m.run.f.a.rights
	if err := policy.policy.Set(rights.Subject{Account: policy.owner, Program: l.m.partnerProgram}, ActionApplicationMessage, "app:native-agent", false); err != nil {
		t.Fatal(err)
	}
	if record, _ := l.awaitEnded(t, id); record.Delivery == nil || record.Delivery.Reason != msg.UndeliveredReasonRefused {
		t.Fatalf("the question whose permission was taken back ended as %+v", record.Delivery)
	}
	l.readmitFinds(t, data)
}

// The package moves the helper's file aside and places a new one while the
// runtime runs while a message waits unread in the chat the helper holds. The chat
// is reconnecting meanwhile: nobody is asked and nothing is started. The
// helper re-admits as the moved helper and reads the message once.
func TestLiveReplaceKeepsOpenChat(t *testing.T) {
	l := newLiveReplace(t)
	l.send(t, "live-replace-question")
	data := l.moveAside(t)
	d := l.m.run.d
	if !chatReconnects(t, d, "native-agent", l.chat) {
		t.Fatal("the chat whose helper runs counts as closed while no file stands at its place")
	}
	if live, why := d.messageReceiverLive(t.Context(), "native-agent", l.chat); live || why != "receiver_lapsed" {
		t.Fatalf("the sender reads %v %q for the reconnecting chat", live, why)
	}
	l.place(t, data)
	instance, outcome := l.helper.apps()
	if outcome != msg.OutcomeOpened {
		t.Fatalf("the moved helper's inbox: %v", outcome)
	}
	page, err := l.helper.messages.Wait(instance, l.chat, msg.ViewBody, "", "", 0)
	if err != nil || len(page.Messages) != 1 || page.Messages[0].IdempotencyKey != "live-replace-question" {
		t.Fatalf("the moved helper's wait: %+v %v", page, err)
	}
	if chatReconnects(t, d, "native-agent", l.chat) {
		t.Fatal("the re-admitted helper's chat still reconnects")
	}
	if n := l.asked.Load(); n != 0 {
		t.Fatalf("the runtime asked %d times for a chat its helper held throughout", n)
	}
}

// The app is turned off while a message waits for its chat and its helper
// keeps running: the message is refused at once. Turning the app on again
// makes the helper a candidate: the chat waits for it, nobody is asked, and
// the helper re-admits and finds nothing.
func TestTurnOnWaitingChatWaitsForReconnect(t *testing.T) {
	l := newLiveReplace(t)
	run, d := l.m.run, l.m.run.d
	l.send(t, "turn-on-question")
	agent1478Set(t, run, "native-agent", agentMoveMark(t, run, "native-agent").RegistrationRevision, false)
	if chatReconnects(t, d, "native-agent", l.chat) {
		t.Fatal("the helper of an app turned off withholds a start")
	}
	agent1478Set(t, run, "native-agent", agentMoveMark(t, run, "native-agent").RegistrationRevision, true)
	answer(t, run.f, agent1478Question(t, run, "native-agent").ID, "keep")
	agent1478Wait(t, run, "native-agent", "enrolled")
	if !chatReconnects(t, d, "native-agent", l.chat) {
		t.Fatal("the chat of an app turned on again counts as closed while its helper runs")
	}
	instance, outcome := l.helper.apps()
	if outcome != msg.OutcomeOpened {
		t.Fatalf("the helper's inbox after the turn on: %v", outcome)
	}
	page, err := l.helper.messages.Wait(instance, l.chat, msg.ViewBody, "", "", 0)
	if err != nil || page.Outcome != msg.OutcomePage || len(page.Messages) != 0 {
		t.Fatalf("the helper's wait after the turn on: %+v %v", page, err)
	}
	if n := l.asked.Load(); n != 0 {
		t.Fatalf("the runtime asked %d times for a chat whose helper came back", n)
	}
}

// Turning the app off while its helper reconnects ends the helper as a
// candidate at once: the chat counts as closed.
func TestTurnOffEndsReconnectingHelper(t *testing.T) {
	l := newLiveReplace(t)
	l.moveAside(t)
	d := l.m.run.d
	if !chatReconnects(t, d, "native-agent", l.chat) {
		t.Fatal("the chat whose helper runs counts as closed while no file stands at its place")
	}
	agent1478Set(t, l.m.run, "native-agent", agentMoveMark(t, l.m.run, "native-agent").RegistrationRevision, false)
	if chatReconnects(t, d, "native-agent", l.chat) {
		t.Fatal("the helper of an app turned off still withholds a start")
	}
}
