//go:build windows

package main

import (
	"context"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"strconv"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	identity "github.com/openabstractions/abstraction-identity"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// movedHelperChat starts the helper with its partner, updates the package
// and opens the helper's chat from the moved file.
func movedHelperChat(t *testing.T) (*movedHelperRun, *msg.MessagesClient, string, *msg.MessagesClient, string) {
	t.Helper()
	m := newMovedHelperRun(t)
	apps, messages := m.helper(t, m.program)
	partner, partnerInstance := m.partner(t, "ctx")
	m.update(t)
	instance, outcome := movedHelperOpen(t, apps, messages, "ctx")
	if outcome != msg.OutcomeOpened {
		t.Fatalf("the moved helper's inbox: %v", outcome)
	}
	return m, messages, instance, partner, partnerInstance
}

func movedHelperListed(rows []msg.Inbox) bool {
	for _, row := range rows {
		if row.Program == "app:native-agent" && row.Context == "ctx" {
			return true
		}
	}
	return false
}

// A wait on the moved helper's empty chat blocks until its own limit and
// answers an empty page.
func TestMovedHelperWaitsOnAnEmptyChat(t *testing.T) {
	_, messages, instance, _, _ := movedHelperChat(t)
	const waitMs = 1000
	began := time.Now()
	page, err := messages.Wait(instance, "ctx", msg.ViewBody, "", "", waitMs)
	if err != nil || page.Outcome != msg.OutcomePage || len(page.Messages) != 0 {
		t.Fatalf("the moved helper's empty wait: %+v %v", page, err)
	}
	if spent := time.Since(began); spent < waitMs*time.Millisecond/2 {
		t.Fatalf("the moved helper's empty wait returned after %v", spent)
	}
}

// A message that arrives while the moved helper waits ends the wait and is
// returned once.
func TestMovedHelperWaitGetsAMessageThatArrives(t *testing.T) {
	m, messages, instance, partner, partnerInstance := movedHelperChat(t)
	type result struct {
		page msg.Page
		err  error
	}
	waited := make(chan result, 1)
	go func() {
		page, err := messages.Wait(instance, "ctx", msg.ViewBody, "", "", 30000)
		waited <- result{page, err}
	}()
	for {
		m.host.messageWatchMu.Lock()
		watching := len(m.host.messageWatches)
		m.host.messageWatchMu.Unlock()
		if watching > 0 {
			break
		}
		select {
		case got := <-waited:
			t.Fatalf("the moved helper's wait ended before a message: %+v %v", got.page, got.err)
		case <-t.Context().Done():
			t.Fatal(t.Context().Err())
		default:
			time.Sleep(time.Millisecond)
		}
	}
	expires := testWaitDeadline(t).UnixMilli()
	note := msg.SendRequest{To: "app:native-agent", Context: "ctx", Kind: msg.KindNote, Body: "arrived during the wait", IdempotencyKey: "moved-during-wait", ExpiresUnixMs: expires}
	if sent, err := partner.Send(partnerInstance, "ctx", note); err != nil || sent.Outcome != msg.OutcomeSent {
		t.Fatalf("partner note: %+v %v", sent, err)
	}
	var got result
	select {
	case got = <-waited:
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}
	if got.err != nil || len(got.page.Messages) != 1 || got.page.Messages[0].Body != note.Body {
		t.Fatalf("the moved helper's wait: %+v %v", got.page, got.err)
	}
	again, err := messages.Wait(instance, "ctx", msg.ViewBody, got.page.Cursor, "", 0)
	if err != nil || len(again.Messages) != 0 {
		t.Fatalf("the message came twice: %+v %v", again, err)
	}
}

// Another app's chat list shows the moved helper's chat.
func TestMovedHelperChatIsInTheAgentList(t *testing.T) {
	_, _, _, partner, _ := movedHelperChat(t)
	page, err := partner.InboxesList(msg.InboxQuery{})
	if err != nil || page.Outcome != msg.OutcomePage || !movedHelperListed(page.Inboxes) {
		t.Fatalf("the agent list: %+v %v", page, err)
	}
}

// The person's chat list shows the chat the moved helper opens at the next
// runtime.
func TestMovedHelperChatIsInThePersonList(t *testing.T) {
	m := newMovedHelperRun(t)
	apps, messages := m.helper(t, m.program)
	partner, _ := m.partner(t, "ctx")
	m.update(t)
	change, err := movedHelperAnnounce(apps, "source")
	if err != nil || change.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("the helper's announce: %+v %v", change, err)
	}
	instance := change.Instance
	if opened, err := messages.InboxOpenChat(instance, "source", "", msg.ChatBinding{}); err != nil || opened.Outcome != msg.OutcomeOpened {
		t.Fatalf("the helper's source: %+v %v", opened, err)
	}
	chat := msg.ChatBinding{ChatID: "moved-chat", ChatTitle: "Moved chat", SourceInstance: instance}
	allocated, err := messages.InboxOpenChat(instance, "source", "", chat)
	if err != nil || allocated.Context == "" {
		t.Fatalf("the helper's chat: %+v %v", allocated, err)
	}
	declared, err := apps.Announce(wire.ApplicationPresence{Application: "native-agent", Instance: instance, LeaseMs: 60000, Interfaces: []wire.ApplicationInterface{}, Contexts: []wire.ApplicationContext{{Name: "source"}, {Name: allocated.Context}}})
	if err != nil || declared.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("the helper's chat announce: %+v %v", declared, err)
	}
	if opened, err := messages.InboxOpenChat(instance, "source", "", chat); err != nil || opened.Outcome != msg.OutcomeOpened || opened.Context != allocated.Context {
		t.Fatalf("the helper's chat inbox: %+v %v", opened, err)
	}
	policy := m.run.f.a.rights
	if err := policy.policy.RegisterAction(ActionApplicationManage); err != nil {
		t.Fatal(err)
	}
	if err := policy.policy.Set(rights.Subject{Account: policy.owner, Program: m.partnerProgram}, ActionApplicationManage, "account", true); err != nil {
		t.Fatal(err)
	}
	d := m.run.d
	restorePeer, restoreOperator := d.connectPeer, d.operator
	d.connectPeer = func(context.Context, *identity.Peer) bool { return true }
	d.operator = func(program string) bool { return oasetup.SamePrograms(program, m.partnerProgram) }
	t.Cleanup(func() { d.connectPeer, d.operator = restorePeer, restoreOperator })
	page, err := partner.InboxesForPerson("")
	if err != nil || page.Outcome != msg.OutcomePage || len(page.Inboxes) != 1 || page.Inboxes[0].Context != allocated.Context {
		t.Fatalf("the person list: %+v %v", page, err)
	}
}

// The paired PC's list judges each chat's holder the same way: the
// moved helper's chat row counts as its app.
func TestMovedHelperChatIsInThePairedList(t *testing.T) {
	m, _, _, _, _ := movedHelperChat(t)
	d := m.run.d
	d.mu.Lock()
	row := d.nativeInboxes.rows["native-agent\x00ctx"]
	d.mu.Unlock()
	if row == nil {
		t.Fatal("no row for the moved helper's chat")
	}
	peer, _, _, _, err := nativeInboxRowPeer(row.pin, row.held, d.now())
	if err != nil {
		t.Fatal(err)
	}
	info, ok, err := d.captureChatHolder(m.run.ctx, peer, row.application)
	if err != nil || !ok || row.admission != nil && !sameNativeInboxAdmission(*row.admission, info) {
		t.Fatalf("the paired list skips the moved helper's chat: %v %v", ok, err)
	}
}

// A moved helper whose file lies where a person can change it is refused.
func TestMovedHelperInAPersonsFolderIsRefused(t *testing.T) {
	m := newMovedHelperRun(t)
	apps, _ := m.helper(t, m.program)
	aside := m.update(t)
	oasetup.HeldImageMachineOwned = func(_ *os.File, path string) error {
		if oasetup.SamePrograms(path, aside) {
			return errors.New("a person's folder")
		}
		return nil
	}
	if change, err := movedHelperAnnounce(apps, "ctx"); err == nil && change.Outcome == wire.ApplicationOutcomeApplied {
		t.Fatal("a moved helper in a person's folder announced as its app")
	}
}

// A moved helper whose file has a second name is refused.
func TestMovedHelperWithALinkedFileIsRefused(t *testing.T) {
	m := newMovedHelperRun(t)
	apps, _ := m.helper(t, m.program)
	aside := m.update(t)
	if err := os.Link(aside, aside+"-link"); err != nil {
		t.Fatal(err)
	}
	if change, err := movedHelperAnnounce(apps, "ctx"); err == nil && change.Outcome == wire.ApplicationOutcomeApplied {
		t.Fatal("a moved helper with a linked file announced as its app")
	}
}

// When the placement records are full a new placement admits nothing and the
// recorded ones keep their bound.
func TestMovedPlacementRecordsRefuseANewPlacementWhenFull(t *testing.T) {
	d := &applicationDirectory{}
	at := time.Now()
	for n := 0; n < movedHelperRecords; n++ {
		d.movedPlacementLocked("app", strconv.Itoa(n), at)
	}
	if got := d.movedPlacementLocked("app", "new", at); !got.IsZero() {
		t.Fatalf("a new placement past the bound got %v", got)
	}
	if got := d.movedPlacementLocked("app", "0", at.Add(time.Hour)); !got.Equal(at) {
		t.Fatalf("a recorded placement lost its bound: %v", got)
	}
}

// An OpenCode chat kept open across a package update watches its headers the
// way the shipped plugin does: a seed read, then a parked wait on that
// revision. A message sent meanwhile changes the headers, and the body read
// that the wake leads to returns it once.
func TestMovedHelperHeadersWatchGetsAMessageOnce(t *testing.T) {
	_, messages, instance, partner, partnerInstance := movedHelperChat(t)
	seed, err := messages.Wait("", "ctx", msg.ViewHeaders, "", "", 0)
	if err != nil || seed.Outcome != msg.OutcomePage || seed.Revision == "" {
		t.Fatalf("the moved helper's header seed: %+v %v", seed, err)
	}
	type result struct {
		page msg.Page
		err  error
	}
	watched := make(chan result, 1)
	go func() {
		page, err := messages.Wait("", "ctx", msg.ViewHeaders, "", seed.Revision, 30000)
		watched <- result{page, err}
	}()
	note := msg.SendRequest{To: "app:native-agent", Context: "ctx", Kind: msg.KindNote, Body: "arrived while the headers were watched", IdempotencyKey: "moved-headers-watch", ExpiresUnixMs: testWaitDeadline(t).UnixMilli()}
	if sent, err := partner.Send(partnerInstance, "ctx", note); err != nil || sent.Outcome != msg.OutcomeSent {
		t.Fatalf("partner note: %+v %v", sent, err)
	}
	var got result
	select {
	case got = <-watched:
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}
	if got.err != nil || got.page.Outcome != msg.OutcomePage || got.page.Revision == seed.Revision || got.page.Unread == nil || *got.page.Unread != 1 || got.page.Wake == "" {
		t.Fatalf("the moved helper's header watch: %+v %v", got.page, got.err)
	}
	body, err := messages.Wait(instance, "ctx", msg.ViewBody, "", "", 0)
	if err != nil || len(body.Messages) != 1 || body.Messages[0].Body != note.Body {
		t.Fatalf("the moved helper's read: %+v %v", body, err)
	}
	again, err := messages.Wait(instance, "ctx", msg.ViewBody, body.Cursor, "", 0)
	if err != nil || len(again.Messages) != 0 {
		t.Fatalf("the message came twice: %+v %v", again, err)
	}
}
