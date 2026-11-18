//go:build windows

package main

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// MSG-NOTE-EXPIRES-UNREAD, architect ruling 2026-11-28, 1: a note prepared
// with no lifetime lives 24 hours. One sent while its receiver runs a
// two-hour turn is delivered when the turn ends.
func TestMessagesNoteOutlivesTwoHourReceiverTurn(t *testing.T) {
	f := messagesObserveFixture(t)
	si, _ := messagesStateOpen(t, f, f.reader, "native-agent", "source")
	ri, _ := messagesStateOpen(t, f, f.other, "other-agent", "target")
	note := msg.KindNote
	prepared, err := f.reader.Prepare(si, "source", msg.PrepareRequest{Receiver: "app:other-agent", Context: "target", Kind: &note, Body: "release handoff"})
	if err != nil || prepared.Outcome != msg.OutcomePage || prepared.SendRequest == nil {
		t.Fatal(prepared, err)
	}
	if got := prepared.SendRequest.ExpiresUnixMs - f.now.UnixMilli(); got != messagePrepareDefaultTTLMs {
		t.Fatal("default note lifetime", got)
	}
	question, err := f.reader.Prepare(si, "source", msg.PrepareRequest{Receiver: "app:other-agent", Context: "target", Body: "ready?"})
	if err != nil || question.SendRequest == nil || question.SendRequest.ExpiresUnixMs != prepared.SendRequest.ExpiresUnixMs || question.SendRequest.AnswerByUnixMs != question.SendRequest.ExpiresUnixMs {
		t.Fatal("default question lifetime", question, err)
	}
	sent, err := f.reader.Send(si, "source", *prepared.SendRequest)
	if err != nil || sent.Outcome != msg.OutcomeSent {
		t.Fatal(sent, err)
	}
	// The receiver's turn runs two hours; expiry progress runs meanwhile.
	for i := 0; i < 8; i++ {
		*f.now = f.now.Add(15 * time.Minute)
		if err := f.store.sweepExpiry(f.run.ctx); err != nil {
			t.Fatal(err)
		}
	}
	page, err := f.other.Wait(ri, "target", msg.ViewBody, "", "", 0)
	if err != nil || page.Outcome != msg.OutcomePage || len(page.Messages) != 1 || page.Messages[0].Body != "release handoff" {
		t.Fatal("note after a two-hour turn", page, err)
	}
	if got, err := f.other.Wait(ri, "target", msg.ViewBody, page.Cursor, "", 0); err != nil || got.Outcome != msg.OutcomePage || len(got.Messages) != 0 {
		t.Fatal("acknowledgement", got, err)
	}
	record, _, err := f.store.readByID(f.run.ctx, sent.MessageID)
	if err != nil || record == nil || !record.Acked {
		t.Fatal("note not delivered", record, err)
	}
}

// noticeRun is chat B (native-agent) and the peer inbox "sender"
// (other-agent) with the peer's instance kept for body reads.
type noticeRun struct {
	*turnWakeRun
	peerInstance string
	sender       messageActor
}

func noticeFixture(t *testing.T) *noticeRun {
	t.Helper()
	f := messagesObserveFixture(t)
	source := fmt.Sprintf("source-%d", time.Now().UnixNano())
	instance, chat := messagesTypedChatAt(t, f, f.reader, "native-agent", "notice-chat", "Notice chat", source)
	peerInstance, _ := messagesStateOpen(t, f, f.other, "other-agent", "sender")
	peer := messageActor{Account: f.otherSubject.Account, Program: f.otherProgram, ObservedProgram: f.otherSubject.Program, Application: "other-agent", Context: "sender"}
	sender, _, _, ok := f.reader.owner(instance, chat)
	if !ok {
		t.Fatal("chat owner missing")
	}
	return &noticeRun{turnWakeRun: &turnWakeRun{f: f, instance: instance, source: source, chat: chat, peer: peer}, peerInstance: peerInstance, sender: sender}
}

// send accepts chat B's note to the peer from a turn with this chain.
func (n *noticeRun) send(t *testing.T, key string, origin []string, lifetime time.Duration, notify bool) msg.SendResult {
	t.Helper()
	f := n.f
	request := n.request(key, msg.KindNote)
	request.ExpiresUnixMs = f.now.Add(lifetime).UnixMilli()
	if notify {
		request.NotifyDelivered = new(true)
	}
	sent := f.store.accept(withMessageOrigin(f.run.ctx, origin), n.sender, f.otherProgram, request, false, "")
	if sent.Outcome != msg.OutcomeSent {
		t.Fatal(sent)
	}
	return sent
}

// MSG-NOTE-EXPIRES-UNREAD, architect ruling 2026-11-28, 2: a note that
// expires unread wakes its sender's chat with the undelivered report at once.
// A notice is one woken hop: the woken turn carries the original's chain plus
// "notice:<message id>". A person-started original gets one waking resend and
// one more notice; what that turn sends wakes nobody, and its notice stays
// quiet. The report wakes nothing more once a body page holds it, and its
// acknowledgement removes the notice sidecar.
func TestMessagesExpiredNoteWakesItsSender(t *testing.T) {
	n := noticeFixture(t)
	f := n.f
	d := f.run.d
	if page := f.reader.headersWait(n.chat, "", 0); page.Outcome != msg.OutcomePage || page.Wake != "" {
		t.Fatal("quiet chat", page)
	}
	// expire lets every short-lived message lapse and returns the sender's
	// headers with the report of id.
	expire := func(id string) msg.Page {
		t.Helper()
		*f.now = f.now.Add(2 * time.Minute)
		if err := f.store.sweepExpiry(f.run.ctx); err != nil {
			t.Fatal(err)
		}
		page := f.reader.headersWait(n.chat, "", 0)
		for _, h := range page.Headers {
			if h.MessageID == id && h.Delivery != nil && *h.Delivery == msg.DeliveryUndelivered {
				return page
			}
		}
		t.Fatal("no undelivered report", id, page)
		return page
	}
	// wake starts the turn the key woke and returns its chain.
	wake := func(key string) []string {
		t.Helper()
		if got, err := f.reader.TurnWake(n.instance, n.chat, key); err != nil || got.Outcome != msg.OutcomePage {
			t.Fatal(got, err)
		}
		return d.messageWakes.origin("native-agent", n.chat, d.now())
	}
	short := func(key string) msg.SendRequest {
		request := n.request(key, msg.KindNote)
		request.ExpiresUnixMs = f.now.Add(time.Minute).UnixMilli()
		return request
	}

	sent := n.send(t, "notice-note", nil, time.Minute, false)
	record, key, err := f.store.readByID(f.run.ctx, sent.MessageID)
	if err != nil || record == nil {
		t.Fatal(record, err)
	}
	page := expire(sent.MessageID)
	if page.Wake == "" {
		t.Fatal("expired note did not wake its sender", page)
	}
	if again := f.reader.headersWait(n.chat, "", 0); again.Wake != page.Wake {
		t.Fatal("the notice key changed between reads", page.Wake, again.Wake)
	}
	// As after a runtime restart: the key resolves through the durable sidecar.
	f.store.wakeMu.Lock()
	clear(f.store.wakeIndex)
	f.store.wakeMu.Unlock()
	first := []string{"notice:" + sent.MessageID}
	if chain := wake(page.Wake); !slices.Equal(chain, first) {
		t.Fatal("notice chain", chain)
	}
	resent, err := f.reader.Send(n.instance, n.chat, short("notice-resend"))
	if err != nil || !slices.Equal(n.storedOrigin(t, resent), first) {
		t.Fatal("resend chain", resent, err)
	}
	if peer := f.other.headersWait("sender", "", 0); peer.Wake == "" {
		t.Fatal("the resend did not wake its receiver", peer)
	}
	// The sender reads the report: its live page holds it and it wakes no more.
	body, err := f.reader.Wait(n.instance, n.chat, msg.ViewBody, "", "", 0)
	if err != nil || body.Outcome != msg.OutcomePage || len(body.Messages) != 1 || body.Messages[0].Header.Delivery == nil || body.Cursor == "" {
		t.Fatal("report page", body, err)
	}
	if page := f.reader.headersWait(n.chat, "", 0); page.Wake != "" {
		t.Fatal("a read report woke again", page)
	}
	if got, err := f.reader.Wait(n.instance, n.chat, msg.ViewBody, body.Cursor, "", 0); err != nil || got.Outcome != msg.OutcomePage || len(got.Messages) != 0 {
		t.Fatal("report acknowledgement", got, err)
	}
	if _, err := os.Stat(f.store.noticePath(key, record.Token)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("acknowledgement left the notice sidecar", err)
	}

	// The resend lapses too: its notice wakes once more, one hop further.
	page = expire(resent.MessageID)
	if page.Wake == "" {
		t.Fatal("the resend's notice did not wake its sender", page)
	}
	second := []string{"notice:" + sent.MessageID, "notice:" + resent.MessageID}
	if chain := wake(page.Wake); !slices.Equal(chain, second) {
		t.Fatal("second notice chain", chain)
	}
	last, err := f.reader.Send(n.instance, n.chat, short("notice-last"))
	if err != nil || !slices.Equal(n.storedOrigin(t, last), second) {
		t.Fatal("second resend chain", last, err)
	}
	if peer := f.other.headersWait("sender", "", 0); peer.Wake != "" {
		t.Fatal("a send at the hop limit woke its receiver", peer)
	}
	if _, err := f.reader.TurnWake(n.instance, n.chat, ""); err != nil {
		t.Fatal(err)
	}
	body, err = f.reader.Wait(n.instance, n.chat, msg.ViewBody, "", "", 0)
	if err != nil || body.Outcome != msg.OutcomePage || len(body.Messages) != 1 || body.Cursor == "" {
		t.Fatal("second report page", body, err)
	}
	if got, err := f.reader.Wait(n.instance, n.chat, msg.ViewBody, body.Cursor, "", 0); err != nil || got.Outcome != msg.OutcomePage {
		t.Fatal("second report acknowledgement", got, err)
	}
	// Its notice stays quiet: the cycle ends after two notices.
	if page := expire(last.MessageID); page.Wake != "" {
		t.Fatal("a notice past the hop limit woke its sender", page)
	}
}

// A delivered report the sender asked for projects no wake key.
func TestMessagesDeliveredReportWakesNothing(t *testing.T) {
	n := noticeFixture(t)
	f := n.f
	sent := n.send(t, "notice-delivered", nil, time.Hour, true)
	page, err := f.other.Wait(n.peerInstance, "sender", msg.ViewBody, "", "", 0)
	if err != nil || len(page.Messages) != 1 {
		t.Fatal(page, err)
	}
	if got, err := f.other.Wait(n.peerInstance, "sender", msg.ViewBody, page.Cursor, "", 0); err != nil || got.Outcome != msg.OutcomePage {
		t.Fatal(got, err)
	}
	headers := f.reader.headersWait(n.chat, "", 0)
	if headers.Outcome != msg.OutcomePage || len(headers.Headers) != 1 || headers.Headers[0].MessageID != sent.MessageID || headers.Headers[0].Delivery == nil || *headers.Headers[0].Delivery != msg.DeliveryDelivered {
		t.Fatal("delivered report", headers)
	}
	if headers.Wake != "" {
		t.Fatal("a delivered report projected a wake key", headers.Wake)
	}
}
