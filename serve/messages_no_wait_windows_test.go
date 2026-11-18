//go:build windows

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	cas "github.com/openabstractions/abstraction-cas/go"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	facaderuntime "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// TestMessagesSendThenReplyWakesSenderWithoutWait: a Codex chat and an
// OpenCode chat run as actual gateway processes against the runtime. Codex
// sends a question with oa_messages_send and gets sent at once. OpenCode's
// watch shows a wake, it reads with oa_messages_read and replies. The reply
// then shows as a wake on Codex's watch, and Codex reads it with
// oa_messages_read. No call names oa_messages_wait.
func TestMessagesSendThenReplyWakesSenderWithoutWait(t *testing.T) {
	folder := t.TempDir()
	raw := messagesGatewayImage(t)
	run, _ := messages1608Fixture(t)
	const (
		codexApp    = "oa-codex-integration"
		opencodeApp = "oa-opencode-integration"
	)
	helpers := map[string]string{}
	programs := map[string]string{}
	for _, agent := range []struct{ name, title string }{{codexApp, "Codex"}, {opencodeApp, "OpenCode"}} {
		helper := filepath.Join(folder, agent.name+".exe")
		if err := os.WriteFile(helper, raw, 0o700); err != nil {
			t.Fatal(err)
		}
		descriptor := wire.ApplicationDescriptor{Name: agent.name, Title: agent.title, Program: identity.NormalizeSubjectProgram(helper)}
		if got := run.d.register(run.ctx, run.f.panel, descriptor); got.Outcome != wire.ApplicationOutcomeApplied {
			t.Fatal(agent.name, got)
		}
		agent1478Set(t, run, agent.name, "", true)
		answer(t, run.f, agent1478Question(t, run, agent.name).ID, "keep")
		agent1478Wait(t, run, agent.name, "enrolled")
		helpers[agent.name], programs[agent.name] = helper, descriptor.Program
	}
	run.d.roleDecode = func([]byte, string) (bool, error) { return false, nil }
	if err := run.d.attachApplicationV3(run.ctx, registration1459Decoder); err != nil {
		t.Fatal(err)
	}
	if err := run.d.refreshMessageParties(run.ctx); err != nil {
		t.Fatal(err)
	}
	policy := run.f.a.rights
	if err := policy.policy.RegisterAction(ActionApplicationMessage); err != nil {
		t.Fatal(err)
	}
	for sender, receiver := range map[string]string{codexApp: opencodeApp, opencodeApp: codexApp} {
		if err := policy.policy.Set(rights.Subject{Account: policy.owner, Program: programs[sender]}, ActionApplicationMessage, "app:"+receiver, true); err != nil {
			t.Fatal(err)
		}
	}
	appEndpoint := fullEndpoint(t, "nowait-applications")
	apps, err := listenApplications(appEndpoint, run.d, policy.owner, func(err error) { t.Log(err) })
	if err != nil {
		t.Fatal(err)
	}
	if apps.messages, err = openMessageStore(run.state, time.Now); err != nil {
		t.Fatal(err)
	}
	apps.messageRights = policy
	opts := facaderuntime.Options{Endpoint: fullEndpoint(t, "nowait-runtime"), LogEndpoint: fullEndpoint(t, "nowait-log"), ConfigEndpoint: fullEndpoint(t, "nowait-config"), ConfigWithoutMachine: true, Sink: remoteTestSink(func(logstore.Record) error { return nil }), Applications: apps, ApplicationsEndpoint: appEndpoint}
	host, err := facaderuntime.Listen(opts)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := runtimeTestContext(t, run.ctx)
	done := make(chan error, 1)
	go func() { done <- host.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		host.Close()
		apps.Close()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})

	codex := &directionGateway{name: "codex", application: codexApp, chat: "22222222-2222-4222-8222-000000000009"}
	opencode := &directionGateway{name: "opencode", application: opencodeApp, chat: "ses_nowait_opencode", title: "OpenCode chat"}
	for _, g := range []*directionGateway{codex, opencode} {
		config, err := json.Marshal(struct {
			Endpoint, State, Application, Context string
			Server                                listen.ServerExpectation
			ChatServer                            bool
		}{opts.Endpoint, t.TempDir(), g.application, "nowait-" + g.name, runtimeExpectation(t), true})
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(ctx, helpers[g.application], "-test.run=^TestAgentStartGatewayFixture$", "-test.count=1")
		cmd.Env = append(os.Environ(), "OA_RECEIVER_START_GATEWAY_FIXTURE="+string(config))
		if g.application == opencodeApp {
			cmd.Env = append(cmd.Env, "OA_OPENCODE_HOST_CHAT_ID="+g.chat, "OA_OPENCODE_HOST_CHAT_TITLE="+g.title)
		} else {
			g.meta = mcp.Meta{"threadId": g.chat}
		}
		g.diagnostics = new(bytes.Buffer)
		cmd.Stderr = g.diagnostics
		g.session, err = mcp.NewClient(&mcp.Implementation{Name: "nowait-host-" + g.name, Version: "fixture"}, nil).Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
		if err != nil {
			t.Fatal("gateway connection", g.name, err, g.diagnostics.String())
		}
		t.Cleanup(func() { g.session.Close() })
	}
	for _, g := range []*directionGateway{codex, opencode} {
		if g.application == opencodeApp {
			g.start(t, ctx, "oa_opencode_session_start", map[string]any{})
		} else {
			g.start(t, ctx, "oa_codex_session_start", map[string]any{})
		}
		for deadline := testWaitDeadline(t); g.context == ""; {
			run.d.mu.Lock()
			if run.d.nativeInboxes != nil {
				for _, row := range run.d.nativeInboxes.rows {
					if row.application == g.application && row.chatID == g.chat && !row.sourceOnly && run.d.receivingNativeInboxLocked(*row) {
						g.context = row.context
					}
				}
			}
			run.d.mu.Unlock()
			if g.context != "" {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("receiving chat inbox never opened", g.name, g.diagnostics.String())
			}
			time.Sleep(50 * time.Millisecond)
		}
	}

	var called []string
	call := func(g *directionGateway, tool string, args map[string]any) map[string]any {
		t.Helper()
		called = append(called, tool)
		return g.call(t, ctx, tool, args)
	}
	// woken is the chat's watch once it offers a wake, the push the plug
	// turns into a turn.
	woken := func(g *directionGateway) {
		t.Helper()
		for deadline := testWaitDeadline(t); ; {
			watch := call(g, "oa_messages_watch", map[string]any{"wait_ms": 0})
			if wake, _ := watch["wake"].(string); wake != "" {
				return
			}
			if time.Now().After(deadline) {
				t.Fatal("no wake", g.name, watch, g.diagnostics.String())
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	read := func(g *directionGateway) []directionMessage {
		t.Helper()
		result := call(g, "oa_messages_read", map[string]any{})
		encoded, _ := json.Marshal(result)
		var page struct {
			Outcome  string             `json:"outcome"`
			Messages []directionMessage `json:"messages"`
		}
		if err := json.Unmarshal(encoded, &page); err != nil || page.Outcome != "page" {
			t.Fatal("read", g.name, string(encoded), err)
		}
		return page.Messages
	}

	out, err := codex.session.CallTool(ctx, &mcp.CallToolParams{Name: "oa_messages_send", Meta: codex.meta, Arguments: map[string]any{"receiver": "OpenCode", "context": opencode.context, "kind": "question", "body": "Which port does the build use?", "idempotency_key": "nowait-1"}})
	called = append(called, "oa_messages_send")
	if err != nil || out.IsError {
		t.Fatal("send", out, err, codex.diagnostics.String())
	}
	sent, _ := json.Marshal(out.StructuredContent)
	if !strings.Contains(string(sent), `"outcome":"sent"`) || !strings.Contains(directionAllText(out), "Continue; its reply comes to this chat by itself.") {
		t.Fatal("send result", string(sent), directionAllText(out))
	}

	woken(opencode)
	question := read(opencode)
	if len(question) != 1 || question[0].Header.From != "app:"+codexApp {
		t.Fatal("question read", question)
	}
	reply := call(opencode, "oa_messages_reply", map[string]any{"message_id": question[0].Header.MessageID, "body": "None; it uses inherited pipes."})
	if reply["outcome"] != "sent" {
		t.Fatal("reply", reply)
	}

	woken(codex)
	answered := read(codex)
	found := false
	for _, m := range answered {
		found = found || m.Body == "None; it uses inherited pipes." && m.Header.From == "app:"+opencodeApp
	}
	if !found {
		t.Fatal("reply read", answered)
	}
	for _, tool := range called {
		if tool == "oa_messages_wait" {
			t.Fatal("a wait call was made", called)
		}
	}
}

// directionAllText joins a tool result's text contents.
func directionAllText(out *mcp.CallToolResult) string {
	var b strings.Builder
	for _, c := range out.Content {
		if text, ok := c.(*mcp.TextContent); ok {
			b.WriteString(text.Text)
			b.WriteString("\n")
		}
	}
	return b.String()
}

// TestMessagesHeldSendReleaseWakesSender: a send to a program the person has
// not allowed is accepted and held. The person allows it; the sender's
// headers then offer a wake, and its read page states the release.
func TestMessagesHeldSendReleaseWakesSender(t *testing.T) {
	f := messagesObserveFixture(t, true)
	instance, sender := messagesStateOpen(t, f, f.reader, "native-agent", "source")
	request := messagesStateRequest(f, "held-release", msg.KindNote)
	first, err := sender.Send(instance, "source", request)
	if err != nil || first.Outcome != msg.OutcomeSent || !first.AwaitingPermission {
		t.Fatal(first, err)
	}
	messagesReceiverPersonAllow(t, f.run, "app:other-agent")
	// The receipt replay reconciles the hold with the person's answer.
	if replay, err := sender.Send(instance, "source", request); err != nil || replay.AwaitingPermission {
		t.Fatal("replay after allow", replay, err)
	}
	headers, err := sender.Wait("", "source", msg.ViewHeaders, "", "", 0)
	if err != nil || headers.Wake == "" || headers.Unread == nil || *headers.Unread < 1 {
		t.Fatal("no wake for the release", headers, err)
	}
	page, err := sender.Wait(instance, "source", msg.ViewBody, "", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range page.Messages {
		if m.Header.Delivery != nil && *m.Header.Delivery == msg.DeliveryQueued && strings.Contains(m.Body, "the person allowed it") {
			return
		}
	}
	t.Fatal("release notice missing", page)
}

// TestMessagesWakeBlockedChatIsNotWatching: a send to a chat whose program
// cannot start a turn answers receiver_watching false with wake_blocked. While
// the send is held for the person, the result says nothing about the chat.
func TestMessagesWakeBlockedChatIsNotWatching(t *testing.T) {
	f := messagesObserveFixture(t, true)
	instance, sender := messagesStateOpen(t, f, f.reader, "native-agent", "source")
	request := messagesStateRequest(f, "blocked-watch", msg.KindNote)
	first, err := sender.Send(instance, "source", request)
	if err != nil || first.Outcome != msg.OutcomeSent || !first.AwaitingPermission {
		t.Fatal(first, err)
	}
	record, _, err := f.store.readByID(f.run.ctx, first.MessageID)
	if err != nil || record == nil {
		t.Fatal(record, err)
	}
	receiving := messageStateReceiver(record, &request)
	if err := f.store.recordChatWakeBlocked(f.run.ctx, receiving.Account, receiving.Program, receiving.Context, true); err != nil {
		t.Fatal(err)
	}
	if held, err := sender.Send(instance, "source", request); err != nil || !held.AwaitingPermission || held.WakeBlocked != nil {
		t.Fatal("held send reads the receiving chat", held, err)
	}
	messagesReceiverPersonAllow(t, f.run, "app:other-agent")
	sent, err := sender.Send(instance, "source", request)
	if err != nil || sent.Outcome != msg.OutcomeSent || sent.AwaitingPermission {
		t.Fatal("replay after allow", sent, err)
	}
	if sent.WakeBlocked == nil || *sent.WakeBlocked != msg.WakeBlockedWakeUnsupported || sent.ReceiverWatching {
		t.Fatal("wake-blocked chat reads as watching", sent)
	}
}

// TestMessagesHeldSendsCappedPerPair: a sender may have five messages held
// for the person's permission to one receiver. The sixth is refused unsent,
// naming the pending permission question. The person's allow releases them,
// and the sender may send again.
func TestMessagesHeldSendsCappedPerPair(t *testing.T) {
	f := messagesObserveFixture(t, true)
	instance, sender := messagesStateOpen(t, f, f.reader, "native-agent", "source")
	var first msg.SendResult
	for i := range messageHeldPairLimit {
		held, err := sender.Send(instance, "source", messagesStateRequest(f, fmt.Sprintf("held-cap-%d", i), msg.KindNote))
		if err != nil || held.Outcome != msg.OutcomeSent || !held.AwaitingPermission {
			t.Fatal(i, held, err)
		}
		if i == 0 {
			first = held
		}
	}
	over, err := sender.Send(instance, "source", messagesStateRequest(f, "held-cap-over", msg.KindNote))
	if err != nil || over.Outcome != msg.OutcomeForbidden || over.Reason != messageHeldPairFullReason || over.MessageID != "" {
		t.Fatal("sixth held send", over, err)
	}
	// The held messages wait in the receiving chat's held file, apart from
	// its queue.
	queued, held := messagesQueueFiles(t, f, first.MessageID)
	if queued != 0 || held != messageHeldPairLimit {
		t.Fatal("held messages outside the held file", queued, held)
	}
	messagesReceiverPersonAllow(t, f.run, "app:other-agent")
	if err := f.reader.host.progressMessages(f.run.ctx); err != nil {
		t.Fatal(err)
	}
	if after, err := sender.Send(instance, "source", messagesStateRequest(f, "held-cap-after", msg.KindNote)); err != nil || after.Outcome != msg.OutcomeSent || after.AwaitingPermission {
		t.Fatal("send after allow", after, err)
	}
}

// TestMessagesReleaseThenExpiryNoticesWakeSeparately: a held send's release
// notice wakes the sender; when the released message then expires unread,
// its not-delivered notice wakes the sender again with a later key.
func TestMessagesReleaseThenExpiryNoticesWakeSeparately(t *testing.T) {
	f := messagesObserveFixture(t, true)
	instance, sender := messagesStateOpen(t, f, f.reader, "native-agent", "source")
	request := messagesStateRequest(f, "release-expiry", msg.KindNote)
	request.ExpiresUnixMs = f.now.Add(20 * time.Second).UnixMilli()
	held, err := sender.Send(instance, "source", request)
	if err != nil || held.Outcome != msg.OutcomeSent || !held.AwaitingPermission {
		t.Fatal(held, err)
	}
	messagesReceiverPersonAllow(t, f.run, "app:other-agent")
	if err := f.reader.host.progressMessages(f.run.ctx); err != nil {
		t.Fatal(err)
	}
	released, err := sender.Wait("", "source", msg.ViewHeaders, "", "", 0)
	if err != nil || released.Wake == "" {
		t.Fatal("no wake for the release", released, err)
	}
	replyExpiryRecord(t, f, held.MessageID)
	*f.now = f.now.Add(30 * time.Second)
	replyExpirySweep(t, f)
	if record := replyExpiryRecord(t, f, held.MessageID); record.Delivery == nil || record.Delivery.State != msg.DeliveryUndelivered || record.Delivery.Reason != msg.UndeliveredReasonExpired {
		t.Fatal("released message did not expire undelivered", record.Delivery)
	}
	// A header read that races the runtime's own progress answers
	// unavailable; the sender reads again.
	var expired msg.Page
	for deadline := testWaitDeadline(t); ; {
		expired, err = sender.Wait("", "source", msg.ViewHeaders, "", "", 0)
		if err != nil {
			t.Fatal(err)
		}
		if expired.Outcome == msg.OutcomePage {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("headers never read", expired)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if expired.Wake <= released.Wake {
		t.Fatal("the expiry notice offers no new wake", released.Wake, expired.Wake)
	}
}

// messagesQueueFiles loads the queue and held file of the chat that message
// id was sent to, the queue under the 0.9.0 runtime's load rule, and counts
// their messages.
func messagesQueueFiles(t *testing.T, f *messagesObserveRun, id string) (queued, held int) {
	t.Helper()
	record, _, err := f.store.readByID(f.run.ctx, id)
	if err != nil || record == nil {
		t.Fatal(record, err)
	}
	request, err := decodeRetainedMessageRequest(record.Spec)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := cas.ReadLimitContext(f.run.ctx, f.store.queuePath(record.Actor.Account, record.Receiver, request.Context), 64<<10)
	if err != nil {
		t.Fatal(err)
	}
	if raw != nil {
		if queued, err = messageQueueLoad090(raw); err != nil {
			t.Fatal("the 0.9.0 runtime cannot load the queue", err)
		}
	}
	raw, err = cas.ReadLimitContext(f.run.ctx, f.store.heldQueuePath(record.Actor.Account, record.Receiver, request.Context), 64<<10)
	if err != nil {
		t.Fatal(err)
	}
	q, err := readMessageQueue(raw)
	if err != nil {
		t.Fatal(err)
	}
	return queued, len(q.Pointers)
}

// messageQueueLoad090 is the 0.9.0 runtime's rule for loading a chat's queue
// file: its exact pointer fields and at most 50 pointers.
func messageQueueLoad090(raw []byte) (int, error) {
	type pointer struct {
		Key, Token, ID, Context, Content string
		AcceptedAt                       int64
		ExpiresUnixMs                    int64 `json:"ExpiresAt"`
		Pending, Queued, Alias, Expired  bool
		EventVersion                     uint64
		EventChange                      string
		DeliveryReport                   string `json:",omitempty"`
	}
	var q struct {
		Profile  string
		Pointers []pointer
	}
	if err := messageStoredJSON(raw, &q); err != nil {
		return 0, err
	}
	if q.Profile != "messages-queue@1" || q.Pointers == nil || len(q.Pointers) > 50 {
		return 0, fmt.Errorf("invalid inbox queue of %d pointers", len(q.Pointers))
	}
	return len(q.Pointers), nil
}

// TestMessagesFullQueueWithHeldLoadsIn090: a chat holding 50 queued
// messages and 5 held for the person's permission keeps a queue the 0.9.0
// runtime loads. Allowing the held ones leaves them held while the queue
// is full. The sender renews its lease as its helper does: 55 sends on a
// busy machine outlast one 60-second lease.
func TestMessagesFullQueueWithHeldLoadsIn090(t *testing.T) {
	f := messagesObserveFixture(t, true)
	// The one-minute presence leases outlast the sends however slowly they run.
	f.run.d.now = func() time.Time { return *f.now }
	instance, sender := messagesStateOpen(t, f, f.reader, "native-agent", "source")
	renew := messagesStateRenewing(t, f, f.reader, "native-agent", "source", instance)
	var first msg.SendResult
	for i := range messageHeldPairLimit {
		renew()
		held, err := sender.Send(instance, "source", messagesStateRequest(f, fmt.Sprintf("full-held-%d", i), msg.KindNote))
		if err != nil || held.Outcome != msg.OutcomeSent || !held.AwaitingPermission {
			t.Fatal(i, held, err)
		}
		if i == 0 {
			first = held
		}
	}
	messagesReceiverPersonAllow(t, f.run, "app:other-agent")
	sent := 0
	for i := 0; sent < 50; i++ {
		if i > 60 {
			t.Fatal("the queue never filled", sent)
		}
		renew()
		out, err := sender.Send(instance, "source", messagesStateRequest(f, fmt.Sprintf("full-queued-%d", i), msg.KindNote))
		if err != nil {
			t.Fatal(i, err)
		}
		if out.Outcome == msg.OutcomeSent && !out.AwaitingPermission {
			sent++
		}
	}
	queued, held := messagesQueueFiles(t, f, first.MessageID)
	if queued+held != 50+messageHeldPairLimit || queued > 50 {
		t.Fatal("mailbox", queued, held)
	}
	if err := f.reader.host.progressMessages(f.run.ctx); err != nil {
		t.Fatal(err)
	}
	if queued, held := messagesQueueFiles(t, f, first.MessageID); queued != 50 || held != messageHeldPairLimit {
		t.Fatal("released messages overfilled the queue", queued, held)
	}
}
