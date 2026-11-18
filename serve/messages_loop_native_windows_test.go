//go:build windows

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	cas "github.com/openabstractions/abstraction-cas/go"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

func TestMessageLoopNativeRuntimeRestartsWithFutureLegacyPairPause(t *testing.T) {
	f := messagesObserveFixture(t)
	f.run.cancel()
	state := f.run.state

	// Preview .3 (6523423622) embedded its messageBudget in messages-pair@1.
	// A cross-program pair exhausted twice in one day had PausedUntil eight
	// hours ahead. The optional Starts, Chats, and ResumedAt may be absent.
	now := time.Now()
	legacy := struct {
		Profile                string
		Pointers               []messagePointer
		Hour, Day, PausedUntil int64
		Count, Exhaustions     int
		Paused                 bool
	}{
		Profile: "messages-pair@1", Pointers: []messagePointer{},
		Hour: now.Unix() / 3600, Day: now.Unix() / 86400,
		PausedUntil: now.Add(8 * time.Hour).UnixMilli(), Count: 20, Exhaustions: 2,
	}
	actor := messageActor{Account: f.self.Account, Program: f.selfProgram}
	path := f.store.pairPath(actor, f.otherProgram)
	body, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if err := cas.ReplaceLimit(path, messageIndexLimit, body); err != nil {
		t.Fatal(err)
	}

	// An installed predecessor creates its Rights marker before its policy.
	// Serve reopens this state with the test programs' saved permissions.
	priorRights := testRights(t, state)
	t.Cleanup(priorRights.close)
	if _, err := priorRights.startMarker(); err != nil {
		t.Fatal(err)
	}
	policy := priorRights.policy
	if err := policy.RegisterAction(ActionApplicationAnnounce); err != nil {
		t.Fatal(err)
	}
	if err := policy.RegisterAction(ActionApplicationMessage); err != nil {
		t.Fatal(err)
	}
	if err := policy.Set(f.self, ActionApplicationAnnounce, "app:native-agent", true); err != nil {
		t.Fatal(err)
	}
	if err := policy.Set(f.otherSubject, ActionApplicationAnnounce, "app:other-agent", true); err != nil {
		t.Fatal(err)
	}
	if err := policy.Set(f.self, ActionApplicationMessage, "app:other-agent", true); err != nil {
		t.Fatal(err)
	}
	pairFile, err := filepath.Rel(state, path)
	if err != nil {
		t.Fatal(err)
	}
	enrollmentBook, err := os.ReadFile(f.run.f.bookPath)
	if err != nil {
		t.Fatal(err)
	}
	// The disposable prior profile has no installed shared gateway. Keep
	// the native image verification independent of the person's installation.
	savedGateway := installedAgentGatewayKey
	installedAgentGatewayKey = func(context.Context) (string, bool, error) { return "", false, nil }
	t.Cleanup(func() { installedAgentGatewayKey = savedGateway })
	options := gatedRuntimeWith(t, func(o *runtimeFlags) {
		copyUpgradeState(t, state, o.stateDir)
		writeStateFile(t, filepath.Join(o.stateDir, "asks", asks.BookFileName), string(enrollmentBook))
	})
	endpoint, err := runtimeApplicationsEndpoint(options)
	if err != nil {
		t.Fatal(err)
	}
	const chat = "ctx"
	inbox := func(program, app string) (*msg.MessagesClient, string) {
		bridge := messagesReceiverBridge(t, program, endpoint)
		announced, err := wire.NewApplicationsClient(bridge).Announce(wire.ApplicationPresence{
			Application: app, LeaseMs: 60000, Interfaces: []wire.ApplicationInterface{},
			Contexts: []wire.ApplicationContext{{Name: chat}},
		})
		if err != nil || announced.Outcome != wire.ApplicationOutcomeApplied {
			t.Fatal(app, "announce", announced, err)
		}
		client := msg.NewMessagesClient(bridge)
		opened, err := client.InboxOpen(announced.Instance, chat, "")
		if err != nil || opened.Outcome != msg.OutcomeOpened {
			t.Fatal(app, "inbox open", opened, err)
		}
		return client, announced.Instance
	}
	sender, senderInstance := inbox(f.selfProgram, "native-agent")
	receiver, receiverInstance := inbox(f.otherProgram, "other-agent")
	request := msg.SendRequest{
		To: "app:other-agent", Context: chat, Kind: msg.KindNote, Body: "first work after restart",
		IdempotencyKey: "work-after-restart", ExpiresUnixMs: now.Add(time.Hour).UnixMilli(),
	}
	sent, err := sender.Send(senderInstance, chat, request)
	if err != nil || sent.Outcome != msg.OutcomeSent || sent.MessageID == "" || sent.AwaitingPermission {
		t.Fatal("first send after startup", sent, err)
	}
	page, err := receiver.Wait(receiverInstance, chat, msg.ViewBody, "", "", 1000)
	if err != nil || len(page.Messages) != 1 || page.Messages[0].Body != request.Body {
		t.Fatal("first message after startup", page, err)
	}
	// Confirm that Send used the exact legacy pair while the pause was still
	// in the future. A write to a different pair could also return sent.
	var pair messagePair
	body, err = cas.ReadLimitContext(t.Context(), filepath.Join(options.stateDir, pairFile), messageIndexLimit)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(body, &pair); err != nil {
		t.Fatal(err)
	}
	if len(pair.Pointers) != 1 || pair.Pointers[0].ID != sent.MessageID || bytes.Contains(body, []byte(`"PausedUntil"`)) || time.Now().UnixMilli() >= legacy.PausedUntil {
		t.Fatal("the exact legacy pair was not updated during the future pause", string(body))
	}
}

func TestMessageLoopNativeWorkSendsOneHundredMessages(t *testing.T) {
	f := messagesObserveFixture(t)
	// The directory reads the fixture's clock, so the one-minute presence
	// leases outlast the hundred sends however slowly they run.
	f.run.d.now = func() time.Time { return *f.now }
	const left, right = "left-work-chat", "right-work-chat"
	a, first := messagesStateOpen(t, f, f.reader, "native-agent", left)
	b, second := messagesStateOpen(t, f, f.other, "other-agent", right)
	deadline := f.now.Add(time.Hour).UnixMilli()
	for i := range 25 {
		out, err := first.Send(a, left, msg.SendRequest{To: "app:other-agent", Context: right, Kind: msg.KindQuestion, Body: fmt.Sprintf("question %d", i),
			IdempotencyKey: fmt.Sprintf("question-%d", i), ExpiresUnixMs: deadline, AnswerByUnixMs: deadline})
		if err != nil || out.Outcome != msg.OutcomeSent {
			t.Fatal(i, out, err)
		}
		answer, err := second.Reply(b, right, out.MessageID, fmt.Sprintf("answer %d", i))
		if err != nil || answer.Outcome != msg.OutcomeSent {
			t.Fatal(i, answer, err)
		}
	}
	for i := range 25 {
		out, err := first.Send(a, left, msg.SendRequest{To: "app:other-agent", Context: right, Kind: msg.KindNote, Body: fmt.Sprintf("new work %d", i),
			IdempotencyKey: fmt.Sprintf("first-%d", i), ExpiresUnixMs: deadline})
		if err != nil || out.Outcome != msg.OutcomeSent {
			t.Fatal(i, out, err)
		}
		out, err = second.Send(b, right, msg.SendRequest{To: "app:native-agent", Context: left, Kind: msg.KindNote, Body: fmt.Sprintf("new work %d", i),
			IdempotencyKey: fmt.Sprintf("second-%d", i), ExpiresUnixMs: deadline})
		if err != nil || out.Outcome != msg.OutcomeSent {
			t.Fatal(i, out, err)
		}
	}
}

func TestMessageLoopNativeDefaultAndExplicitLimitsStopOneThreadAndNewSendWorks(t *testing.T) {
	for _, scenario := range []struct {
		name     string
		limit    int
		explicit bool
	}{{"default", 24, false}, {"explicit-six", 6, true}, {"explicit-twelve", 12, true}, {"explicit-twenty-four", 24, true}} {
		t.Run(scenario.name, func(t *testing.T) {
			assertNativeLoopStopsAt(t, scenario.limit, scenario.explicit)
		})
	}
}

func assertNativeLoopStopsAt(t *testing.T, limit int, explicit bool) {
	t.Helper()
	f := messagesObserveFixture(t)
	// The one-minute presence leases outlast the sends however slowly they run.
	f.run.d.now = func() time.Time { return *f.now }
	f.store.loopLimit = f.store.configuredMessageLoopLimit
	if explicit {
		setMessageLoopFixtureLimit(t, f.store, limit)
	}
	const left, right = "left-loop-chat", "right-loop-chat"
	a, first := messagesStateOpen(t, f, f.reader, "native-agent", left)
	b, second := messagesStateOpen(t, f, f.other, "other-agent", right)
	deadline := f.now.Add(time.Hour).UnixMilli()
	request := msg.SendRequest{To: "app:other-agent", Context: right, Kind: msg.KindNote, Body: "start work",
		IdempotencyKey: "first", ExpiresUnixMs: deadline}
	parent, err := first.Send(a, left, request)
	if err != nil || parent.Outcome != msg.OutcomeSent {
		t.Fatal(parent, err)
	}
	for i := range limit {
		send, instance, source := second, b, right
		if i%2 != 0 {
			send, instance, source = first, a, left
		}
		out, err := send.Reply(instance, source, parent.MessageID, fmt.Sprintf("response %d", i))
		if i == limit-1 {
			if err != nil || out.Outcome != msg.OutcomeForbidden || out.Reason != "loop" ||
				out.LoopReplies != int64(limit) || out.MessageID != "" {
				t.Fatal(i, out, err)
			}
		} else {
			if err != nil || out.Outcome != msg.OutcomeSent || out.LoopReplies != 0 || out.ContextID != parent.ContextID {
				t.Fatal(i, out, err)
			}
			parent = out
		}
	}
	stops, err := f.store.messageLoopStops(t.Context())
	if err != nil || len(stops) != 1 || stops[0].Replies != limit {
		t.Fatal("unexpected native stop", stops, err)
	}
	request.Body, request.IdempotencyKey = "different work", "new"
	out, err := first.Send(a, left, request)
	if err != nil || out.Outcome != msg.OutcomeSent || out.ContextID == parent.ContextID {
		t.Fatal(out, err)
	}
	answer, err := second.Reply(b, right, out.MessageID, "a reply in the new conversation")
	if err != nil || answer.Outcome != msg.OutcomeSent || answer.ContextID != out.ContextID {
		t.Fatal(answer, err)
	}
}

func TestMessageLoopNativeOwnerExchangeAtDefault(t *testing.T) {
	// The retained November 30 exchange contributed only ordered kinds and
	// one-based parent ordinals. Use identical inert bodies inside a thread
	// to exercise the repeat surcharge without sampling any original text.
	raw, err := os.ReadFile(filepath.Join("testdata", "owner-message-exchange-20261130.json"))
	if err != nil {
		t.Fatal(err)
	}
	var steps []struct {
		Kind   string `json:"kind"`
		Parent int    `json:"parent"`
	}
	if err := json.Unmarshal(raw, &steps); err != nil || len(steps) != 73 {
		t.Fatalf("read all 73 accepted records: %v", err)
	}
	f := messagesObserveFixture(t)
	f.store.loopLimit = f.store.configuredMessageLoopLimit
	// The directory reads the two inboxes' 60 s leases on a held clock: the
	// 73 records took 64 s on a busy machine, and the lease's lapse refused
	// record 72 as forbidden.
	held := f.run.d.now()
	f.run.d.now = func() time.Time { return held }
	const left, right = "owner-replay-left", "owner-replay-right"
	a, first := messagesStateOpen(t, f, f.reader, "native-agent", left)
	b, second := messagesStateOpen(t, f, f.other, "other-agent", right)
	clients := [2]*msg.MessagesClient{first, second}
	instances := [2]string{a, b}
	chats := [2]string{left, right}
	applications := [2]string{"app:native-agent", "app:other-agent"}
	deadline := f.now.Add(time.Hour).UnixMilli()
	type acceptedStep struct {
		id, thread, placeholder string
		sentBy                  int
	}
	accepted := make([]acceptedStep, len(steps)+1)
	seen, roots := map[string]bool{}, map[string]bool{}
	for i, step := range steps {
		ordinal := i + 1
		if step.Parent < 0 || step.Parent >= ordinal {
			t.Fatalf("invalid parent ordinal at record %d", ordinal)
		}
		var out msg.SendResult
		sender, placeholder := i%2, fmt.Sprintf("inert fixture thread %d", ordinal)
		parent := accepted[step.Parent]
		if step.Parent == 0 {
			request := msg.SendRequest{To: applications[1-sender], Context: chats[1-sender], Kind: msg.KindNote,
				Body: placeholder, IdempotencyKey: fmt.Sprintf("owner-exchange-%d", ordinal), ExpiresUnixMs: deadline}
			switch step.Kind {
			case "question":
				request.Kind, request.AnswerByUnixMs = msg.KindQuestion, deadline
			case "note":
			default:
				t.Fatalf("unparented record %d has kind %s", ordinal, step.Kind)
			}
			out, err = clients[sender].Send(instances[sender], chats[sender], request)
		} else {
			sender, placeholder = 1-parent.sentBy, parent.placeholder
			out, err = clients[sender].Reply(instances[sender], chats[sender], parent.id, placeholder)
		}
		if err != nil || out.Outcome != msg.OutcomeSent || out.MessageID == "" || seen[out.MessageID] {
			t.Fatalf("record %d was not independently accepted: %s, %s, %v", ordinal, out.Outcome, out.Reason, err)
		}
		if step.Parent == 0 {
			if roots[out.ContextID] {
				t.Fatalf("unparented record %d reused a thread", ordinal)
			}
			roots[out.ContextID] = true
		} else if out.ContextID != parent.thread {
			t.Fatalf("record %d changed the observed thread", ordinal)
		}
		record, _, err := f.store.readByID(t.Context(), out.MessageID)
		if err != nil || record == nil {
			t.Fatalf("read accepted record %d: %v", ordinal, err)
		}
		stored, err := decodeRetainedMessageRequest(record.Spec)
		if err != nil || stored.Kind.String() != step.Kind || stored.ReplyTo != parent.id {
			t.Fatalf("record %d did not preserve kind and parent: %v", ordinal, err)
		}
		seen[out.MessageID] = true
		accepted[ordinal] = acceptedStep{out.MessageID, out.ContextID, placeholder, sender}
	}
	if len(roots) != 46 {
		t.Fatalf("replayed %d threads; want 46", len(roots))
	}
	if stops, err := f.store.messageLoopStops(t.Context()); err != nil || len(stops) != 0 {
		t.Fatalf("owner exchange stopped at its default: %d stops, %v", len(stops), err)
	}
}
