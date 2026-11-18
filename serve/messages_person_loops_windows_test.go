//go:build windows

package main

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

func TestMessageLoopContinuationChecksCursorBeforeReadingRows(t *testing.T) {
	f := messagesObserveFixture(t)
	f.run.d.roleDecode = func([]byte, string) (bool, error) { return false, nil }
	if err := f.run.d.attachApplicationV3(f.run.ctx, registration1459Decoder); err != nil {
		t.Fatal(err)
	}
	messagesPersonPermitOperator(t, f)
	description := msg.EndpointDescription{Outcome: msg.EndpointDescriptionOutcomeDescribed, Services: []msg.EndpointServiceState{{
		Service: "abstraction.facade/messages@1", Readiness: msg.EndpointServiceReadinessReady,
		Capabilities: map[string]string{"LoopsForPerson.cursor": "true"},
	}}}
	client := messagesStateClient(f.reader).WithDescription(description)
	conversation := messageLoopConversation{Account: f.self.Account,
		First:  messageLoopEndpoint{Program: f.selfProgram, Application: "native-agent", Context: "left"},
		Second: messageLoopEndpoint{Program: f.otherProgram, Application: "other-agent", Context: "right"},
	}
	pair := messageLoopPairKey(f.selfProgram, f.otherProgram)
	for i := 1; i <= messageLoopPageStops+1; i++ {
		conversation.Thread = fmt.Sprintf("%064x", i)
		key := conversation.key()
		row := messageLoopState{Profile: "messages-reply-loop@1", Owner: f.store.ownerNonce, Conversation: conversation,
			ExpiresAt: f.now.Add(time.Hour).UnixMilli(), Stop: &messageLoopStop{
				Pair: pair, Conversation: key, StopID: fmt.Sprintf("%048x", i), StoppedAt: f.now.UnixMilli(), Replies: 24,
				FirstApplication: "native-agent", SecondApplication: "other-agent", FirstContext: "left", SecondContext: "right",
			}}
		if err := f.store.writeLoopState(f.run.ctx, key, &row); err != nil {
			t.Fatal(err)
		}
	}
	first, err := client.LoopsForPerson()
	if err != nil || first.Outcome != msg.OutcomePage || first.Cursor == "" || len(first.Pairs) != 1 || len(first.Pairs[0].Stops) != messageLoopPageStops {
		t.Fatalf("first native page: %s %d pairs, cursor %q, %v", first.Outcome, len(first.Pairs), first.Cursor, err)
	}
	last, err := client.LoopsForPersonWithCursor(&first.Cursor)
	if err != nil || last.Outcome != msg.OutcomePage || last.Cursor != "" || len(last.Pairs) != 1 || len(last.Pairs[0].Stops) != 1 ||
		last.Pairs[0].ID != pair || last.Pairs[0].Stops[0].Conversation <= first.Pairs[0].Stops[messageLoopPageStops-1].Conversation {
		t.Fatalf("native continuation did not return the remaining sorted stop: %+v %v", last, err)
	}
	twelve := int32(12)
	if applied, err := client.SetLoopRepliesForPerson(msg.LoopRepliesEdit{Revision: first.Revision, Replies: &twelve}); err != nil || applied.Outcome != msg.OutcomePage {
		t.Fatal(applied, err)
	}
	path := f.store.loopStopDir()
	if err := os.Rename(path, path+"-fixture"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if state, err := client.LoopsForPerson(); err != nil || state.Outcome != msg.OutcomeUnavailable {
		t.Fatalf("test did not make stop enumeration unavailable: %+v %v", state, err)
	}
	for _, cursor := range []string{"unreadable", first.Cursor, first.Cursor + "a"} {
		state, err := client.LoopsForPersonWithCursor(&cursor)
		if err != nil || state.Outcome != msg.OutcomeGap || state.Cursor != "" || state.Revision != "" || len(state.Pairs) != 0 {
			t.Fatalf("unusable cursor did not return an empty gap: %+v %v", state, err)
		}
	}
	other := messagesStateClient(f.other).WithDescription(description)
	if state, err := other.LoopsForPersonWithCursor(&first.Cursor); err != nil || state.Outcome != msg.OutcomeForbidden || len(state.Pairs) != 0 {
		t.Fatalf("ordinary caller reached cursor evaluation: %+v %v", state, err)
	}
}

func TestMessageLoopPersonSettingsAndExactStop(t *testing.T) {
	f := messagesObserveFixture(t)
	f.run.d.roleDecode = func([]byte, string) (bool, error) { return false, nil }
	if err := f.run.d.attachApplicationV3(f.run.ctx, registration1459Decoder); err != nil {
		t.Fatal(err)
	}
	f.store.loopLimit = f.store.configuredMessageLoopLimit
	operator := f.reader
	if state, err := messagesStateClient(operator).LoopsForPerson(); err != nil || state.Outcome != msg.OutcomeForbidden || state.Revision != "" || len(state.Pairs) != 0 {
		t.Fatalf("agent read person settings through native messages: %+v %v", state, err)
	}
	messagesPersonPermitOperator(t, f)
	read := func(owner *messagesReceiver) (msg.LoopPage, msg.Outcome) {
		t.Helper()
		page, err := owner.LoopsForPerson()
		if err != nil {
			t.Fatal(err)
		}
		return page, page.Outcome
	}
	page, outcome := read(operator)
	pair := messageLoopPairKey(f.selfProgram, f.otherProgram)
	if outcome != msg.OutcomePage || page.Replies != 24 || len(page.Pairs) != 1 || page.Pairs[0].ID != pair ||
		page.Pairs[0].Replies != nil || len(page.Pairs[0].Stops) != 0 {
		t.Fatalf("initial person settings: %+v %s", page, outcome)
	}
	if outcome := f.other.setMessageLoopRepliesForPerson(page.Revision, "", new(int)); outcome != msg.OutcomeForbidden {
		t.Fatalf("other agent changed person settings: %s", outcome)
	}
	if outcome := operator.setMessageLoopRepliesForPerson(page.Revision, messageDigest("other pair"), new(int)); outcome != msg.OutcomeConflict {
		t.Fatalf("unobserved pair received an override: %s", outcome)
	}
	six := int32(6)
	client := messagesStateClient(operator)
	if edit, err := client.SetLoopRepliesForPerson(msg.LoopRepliesEdit{Revision: page.Revision, Replies: &six}); err != nil || edit.Outcome != msg.OutcomePage {
		t.Fatalf("native person could not set the test threshold: %+v %v", edit, err)
	}
	if state, err := client.LoopsForPerson(); err != nil || state.Outcome != msg.OutcomePage || state.Replies != six {
		t.Fatalf("chosen limit: %+v %v", state, err)
	}

	const left, right = "left-loop-control", "right-loop-control"
	leftInstance, first := messagesStateOpen(t, f, f.reader, "native-agent", left)
	rightInstance, second := messagesStateOpen(t, f, f.other, "other-agent", right)
	deadline := f.now.Add(time.Hour).UnixMilli()
	parent, err := first.Send(leftInstance, left, msg.SendRequest{To: "app:other-agent", Context: right, Kind: msg.KindNote, Body: "first note", IdempotencyKey: "loop-person", ExpiresUnixMs: deadline})
	if err != nil || parent.Outcome != msg.OutcomeSent {
		t.Fatal(parent, err)
	}
	for i := range 6 {
		send, instance, source := second, rightInstance, right
		if i%2 != 0 {
			send, instance, source = first, leftInstance, left
		}
		reply, err := send.Reply(instance, source, parent.MessageID, fmt.Sprintf("reply %d", i))
		if i == 5 {
			if err != nil || reply.Reason != "loop" {
				t.Fatal(reply, err)
			}
			break
		}
		if err != nil || reply.Outcome != msg.OutcomeSent {
			t.Fatal(reply, err)
		}
		parent = reply
	}
	page, outcome = read(operator)
	if outcome != msg.OutcomePage || len(page.Pairs) != 1 || len(page.Pairs[0].Stops) != 1 {
		t.Fatalf("stopped conversation was missing: %+v %s", page, outcome)
	}
	stop := page.Pairs[0].Stops[0]
	remote := *operator
	remote.remote = &messageRemoteCall{}
	if state, outcome := read(&remote); outcome != msg.OutcomeForbidden || state.Revision != "" || len(state.Pairs) != 0 {
		t.Fatalf("remote call received the person's settings: %+v %s", state, outcome)
	}
	if outcome := remote.setMessageLoopRepliesForPerson(page.Revision, pair, new(int)); outcome != msg.OutcomeForbidden {
		t.Fatalf("remote call changed the person's settings: %s", outcome)
	}
	if outcome := remote.continueMessageLoopForPerson(stop.Conversation, stop.ID); outcome != msg.OutcomeForbidden {
		t.Fatalf("remote call reset the person's stopped conversation: %s", outcome)
	}
	twelve := 12
	if outcome := operator.setMessageLoopRepliesForPerson(page.Revision, pair, &twelve); outcome != msg.OutcomePage {
		t.Fatalf("person could not raise the exact pair limit: %s", outcome)
	}
	raised, outcome := read(operator)
	if outcome != msg.OutcomePage || len(raised.Pairs) != 1 || raised.Pairs[0].Replies == nil ||
		*raised.Pairs[0].Replies != int32(twelve) || len(raised.Pairs[0].Stops) != 0 {
		t.Fatalf("previous stop remained active above its threshold: %+v %s", raised, outcome)
	}
	if outcome := operator.setMessageLoopRepliesForPerson(raised.Revision, pair, nil); outcome != msg.OutcomePage {
		t.Fatalf("person could not restore the global setting: %s", outcome)
	}
	page, outcome = read(operator)
	if outcome != msg.OutcomePage || len(page.Pairs) != 1 || page.Pairs[0].Replies != nil ||
		len(page.Pairs[0].Stops) != 1 || page.Pairs[0].Stops[0].ID != stop.ID {
		t.Fatalf("threshold edit rewrote the stopped conversation: %+v %s", page, outcome)
	}
	if outcome := f.other.continueMessageLoopForPerson(stop.Conversation, stop.ID); outcome != msg.OutcomeForbidden {
		t.Fatalf("agent reset the stopped conversation: %s", outcome)
	}
	if outcome := operator.continueMessageLoopForPerson(stop.Conversation, strings.Repeat("a", 48)); outcome != msg.OutcomeConflict {
		t.Fatalf("stale stop generation reset the conversation: %s", outcome)
	}
	if outcome := operator.continueMessageLoopForPerson(stop.Conversation, stop.ID); outcome != msg.OutcomePage {
		t.Fatalf("person could not reset the exact stopped conversation: %s", outcome)
	}
	if reply, err := first.Reply(leftInstance, left, parent.MessageID, "reply 5"); err != nil || reply.Outcome != msg.OutcomeSent {
		t.Fatalf("stopped thread did not continue: %+v %v", reply, err)
	}
	if outcome := operator.setMessageLoopRepliesForPerson(page.Revision, pair, &twelve); outcome != msg.OutcomePage {
		t.Fatalf("person could not set a pair override: %s", outcome)
	}
	updated, outcome := read(operator)
	if outcome != msg.OutcomePage || updated.Revision == page.Revision || len(updated.Pairs) != 1 ||
		updated.Pairs[0].Replies == nil || *updated.Pairs[0].Replies != int32(twelve) || len(updated.Pairs[0].Stops) != 0 {
		t.Fatalf("override or continued state missing: %+v %s", updated, outcome)
	}
}
