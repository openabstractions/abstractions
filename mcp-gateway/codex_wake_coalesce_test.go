package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// coalesceInbox is a Codex chat's inbox: incoming messages keyed in order,
// a body read returns every unacknowledged one, and a read with its cursor
// acknowledges them.
type coalesceInbox struct {
	*messagesProbe
	context  string
	messages []wire.Message
	acked    int
	received int
}

func (p *coalesceInbox) add(n int, at time.Time) {
	p.messages = append(p.messages, wire.Message{Header: wire.Header{MessageID: fmt.Sprintf("peer-note-%d", n), From: "app:peer", FromContext: "peer", To: "app:oa-codex-integration", Context: p.context, ContextID: "inert-thread", Kind: wire.KindReply, ExpiresUnixMs: at.Add(24 * time.Hour).UnixMilli()}, IdempotencyKey: fmt.Sprintf("note-%d", n), Body: "inert note body"})
}

func (p *coalesceInbox) Wait(instance, contextName string, view wire.View, after, revision string, waitMs int64) (wire.Page, error) {
	p.messagesProbe.Wait(instance, contextName, view, after, revision, waitMs)
	page := wire.Page{Outcome: wire.OutcomePage, Messages: []wire.Message{}, Headers: []wire.Header{}}
	if view == wire.ViewHeaders {
		page.Revision = fmt.Sprintf("observed-%d-%d", len(p.messages), p.acked)
		for _, m := range p.messages[p.acked:] {
			page.Headers = append(page.Headers, m.Header)
		}
		if len(p.messages) > p.acked {
			page.Wake = fmt.Sprintf("%04d", len(p.messages))
			page.OldestWake = fmt.Sprintf("%04d", p.acked+1)
		}
		return page, nil
	}
	if after != "" {
		if after != fmt.Sprintf("cursor-%d", p.received) {
			page.Outcome = wire.OutcomeGap
			return page, nil
		}
		p.acked = p.received
	}
	if len(p.messages) == p.acked {
		return page, nil
	}
	p.received = len(p.messages)
	page.Cursor = fmt.Sprintf("cursor-%d", p.received)
	page.Messages = append(page.Messages, p.messages[p.acked:]...)
	return page, nil
}

// coalesceFixture is the real Codex connector of one chat: its wake ledger,
// its queue path and its inbox reads, against the test binary standing in
// for the Codex CLI and its app-server with a host queue kept in a file.
type coalesceFixture struct {
	t        *testing.T
	ctx      context.Context
	at       time.Time
	thread   string
	program  string
	inbox    *coalesceInbox
	state    *codexWakeState
	backend  *messagesBackend
	queue    codexSetupRunner
	queueLog string
}

func newCoalesceFixture(t *testing.T) *coalesceFixture {
	_, ctx, _ := diagnosticFixture(t)
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	f := &coalesceFixture{t: t, ctx: ctx, at: time.Unix(2000000, 0), thread: codexAttachThread, program: program}
	f.queueLog = filepath.Join(t.TempDir(), "host-queue.json")
	t.Setenv("OA_CODEX_ATTACH_FIXTURE", "1")
	t.Setenv("OA_CODEX_QUEUE_FILE", f.queueLog)
	chat := "chat-" + strings.Repeat("4", 48)
	f.state, err = codexWakeReceiptWithRandom(ctx, "oa-codex-integration", chat, f.thread, rand.Reader, func() time.Time { return f.at })
	if err != nil {
		t.Fatal(err)
	}
	f.inbox = &coalesceInbox{messagesProbe: new(messagesProbe), context: chat}
	f.backend = &messagesBackend{application: "oa-codex-integration", instance: "owned-source", contextName: chat, native: func(context.Context) (nativeMessages, error) {
		return wire.NewMessagesClient(&wire.MessagesDispatcher{Handler: f.inbox}), nil
	}}
	f.backend.useWakeState(f.state)
	f.backend.hostQueue = newCodexHostQueue(f.thread)
	directory := t.TempDir()
	t.Cleanup(f.backend.hostQueue.use(program, directory))
	queue := codexReceivingQueue(ctx, f.backend, &codexReceiverTestCLI{}, f.thread, runCodexSetupCLI, f.state)
	f.queue = func(ctx context.Context, _, _ string, _ []string) (codexCLIResult, error) {
		return queue(ctx, program, directory, nil)
	}
	return f
}

// hostWakes returns the OA wake tickets and the other inputs queued in the
// chat's host thread, in queue order.
func (f *coalesceFixture) hostWakes() (wakes, others []string) {
	f.t.Helper()
	items, err := codexQueueFixtureLoad()
	if err != nil {
		f.t.Fatal(err)
	}
	for _, item := range items {
		if item.Thread != f.thread {
			continue
		}
		raw := []byte(fmt.Sprintf(`{"type":"text","text":%q}`, item.Text))
		if ticket, ok := codexQueuedWake([]json.RawMessage{raw}); ok {
			wakes = append(wakes, ticket)
		} else {
			others = append(others, item.Text)
		}
	}
	return wakes, others
}

// deliver adds message n and runs the connector's queue path once, as the
// receiver does for a new wake key.
func (f *coalesceFixture) deliver(n int) error {
	f.inbox.add(n, f.at)
	_, err := f.queue(f.ctx, "", "", nil)
	return err
}

func (f *coalesceFixture) read(after string) wire.Page {
	f.t.Helper()
	page, err := f.backend.MessagesWait(f.ctx, gateway.MessagesWaitInput{WaitMs: 0, After: after})
	if err != nil || page.Outcome != wire.OutcomePage {
		f.t.Fatal("chat read", page, err)
	}
	return page
}

// Ten messages to a chat that stays busy for hours leave exactly one OA wake
// queued: within its lease the held wake covers them, and past the lease the
// new wake replaces it. After the chat reads its inbox, the next message
// queues a new wake.
func TestCodexBusyChatHoldsOneQueuedWake(t *testing.T) {
	f := newCoalesceFixture(t)
	if _, err := codexQueueFixtureAdd(f.thread, "the person's own queued input"); err != nil {
		t.Fatal(err)
	}
	if _, err := codexQueueFixtureAdd(codexOtherThread, codexQueuedWakePrompt("0badc0de")); err != nil {
		t.Fatal(err)
	}
	queued := 0
	for n := 1; n <= 10; n++ {
		err := f.deliver(n)
		switch {
		case err == nil:
			queued++
		case !errors.Is(err, errCodexWakeBusy):
			t.Fatal("message", n, err)
		}
		wakes, others := f.hostWakes()
		if len(wakes) != 1 || len(others) != 1 {
			t.Fatal("a busy chat's host queue holds more than one OA wake", n, wakes, others)
		}
		f.at = f.at.Add(20 * time.Minute)
	}
	if queued < 3 {
		t.Fatal("the lease never expired while the chat stayed busy", queued)
	}
	wakes, _ := f.hostWakes()
	held := wakes[0]
	if pending, err := f.state.Pending(f.ctx); err != nil || pending != held {
		t.Fatal("the ledger holds a wake other than the queued one", pending, held, err)
	}
	page := f.read("")
	if len(page.Messages) != 10 {
		t.Fatal("chat read", len(page.Messages))
	}
	if wakes, others := f.hostWakes(); len(wakes) != 0 || len(others) != 1 {
		t.Fatal("a read left a queued wake for messages it read, or removed the person's input", wakes, others)
	}
	if pending, err := f.state.Pending(f.ctx); err != nil || pending != "" {
		t.Fatal("the withdrawn wake still holds the chat's slot", pending, err)
	}
	f.read(page.Cursor)
	if err := f.deliver(11); err != nil {
		t.Fatal("the next message after a read queued no wake", err)
	}
	if wakes, _ := f.hostWakes(); len(wakes) != 1 || wakes[0] == held {
		t.Fatal("the next message did not queue one new wake", wakes, held)
	}
	// The other thread's queue is never touched.
	items, _ := codexQueueFixtureLoad()
	other := 0
	for _, item := range items {
		if item.Thread == codexOtherThread {
			other++
		}
	}
	if other != 1 {
		t.Fatal("another thread's queue changed", other)
	}
}

// Three messages read through the chat's own oa_messages_wait, without the
// wake's ticket, leave no wake queued, and the connector queues none for
// them afterwards.
func TestCodexChatOwnReadLeavesNoStaleWake(t *testing.T) {
	f := newCoalesceFixture(t)
	if err := f.deliver(1); err != nil {
		t.Fatal(err)
	}
	for n := 2; n <= 3; n++ {
		if err := f.deliver(n); !errors.Is(err, errCodexWakeBusy) {
			t.Fatal("a held wake let another one queue", n, err)
		}
		f.at = f.at.Add(time.Minute)
	}
	if wakes, _ := f.hostWakes(); len(wakes) != 1 {
		t.Fatal(wakes)
	}
	if page := f.read(""); len(page.Messages) != 3 {
		t.Fatal("chat read", len(page.Messages))
	}
	if wakes, _ := f.hostWakes(); len(wakes) != 0 {
		t.Fatal("a stale wake stayed queued after the chat read its messages", wakes)
	}
	// The receiver's next recheck sees the same three unread keys.
	if _, err := f.queue(f.ctx, "", "", nil); !errors.Is(err, errCodexWakeStale) {
		t.Fatal("the connector queued a wake for messages the chat already read", err)
	}
	if wakes, _ := f.hostWakes(); len(wakes) != 0 {
		t.Fatal(wakes)
	}
}

// A reply that leaves nothing unread withdraws the queued wake too; a reply
// while another message is unread keeps it.
func TestCodexReplyWithdrawsWakeOnceAllRead(t *testing.T) {
	f := newCoalesceFixture(t)
	if err := f.deliver(1); err != nil {
		t.Fatal(err)
	}
	if err := f.deliver(2); !errors.Is(err, errCodexWakeBusy) {
		t.Fatal(err)
	}
	if out, err := f.backend.MessagesReply(f.ctx, gateway.MessagesReplyInput{MessageID: "peer-note-1", Body: "answer"}); err != nil || out.Outcome != wire.OutcomeSent {
		t.Fatal(out, err)
	}
	if wakes, _ := f.hostWakes(); len(wakes) != 1 {
		t.Fatal("a reply withdrew the wake for an unread message", wakes)
	}
	f.inbox.acked = len(f.inbox.messages)
	if out, err := f.backend.MessagesReply(f.ctx, gateway.MessagesReplyInput{MessageID: "peer-note-2", Body: "answer"}); err != nil || out.Outcome != wire.OutcomeSent {
		t.Fatal(out, err)
	}
	if wakes, _ := f.hostWakes(); len(wakes) != 0 {
		t.Fatal("a reply with nothing unread left the wake queued", wakes)
	}
	if err := f.deliver(3); err != nil {
		t.Fatal("the next message queued no wake", err)
	}
}

// The woken turn's own read, with its ticket, consumes the wake the host
// already took; the connector deletes nothing then.
func TestCodexTicketedReadKeepsHostQueue(t *testing.T) {
	f := newCoalesceFixture(t)
	if err := f.deliver(1); err != nil {
		t.Fatal(err)
	}
	wakes, _ := f.hostWakes()
	if len(wakes) != 1 {
		t.Fatal(wakes)
	}
	page, err := f.backend.MessagesWait(f.ctx, gateway.MessagesWaitInput{WaitMs: 0, WakeTicket: wakes[0]})
	if err != nil || page.Outcome != wire.OutcomePage {
		t.Fatal(page, err)
	}
	if pending, err := f.state.Pending(f.ctx); err != nil || pending != "" {
		t.Fatal("the ticketed read did not consume its wake", pending, err)
	}
	if after, _ := f.hostWakes(); len(after) != 1 {
		t.Fatal("a ticketed read changed the host queue", after)
	}
}
