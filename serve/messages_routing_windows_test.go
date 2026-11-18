//go:build windows

package main

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// Architect ruling 2026-11-12 (messages CONTRACT, "Program-only routing and
// chat disclosure"), through the runtime Messages service: a sender in its own
// context and Claude-integration chats owned by another native process.

const routingClaude = "oa-claude-integration"

type routingRun struct {
	t      *testing.T
	f      *messagesObserveRun
	si     string
	sender *msg.MessagesClient
}

func newRoutingRun(t *testing.T) *routingRun {
	f := messagesObserveFixtureNamed(t, routingClaude, routingClaude+".exe")
	si, sender := messagesStateOpen(t, f, f.reader, "native-agent", "source")
	return &routingRun{t: t, f: f, si: si, sender: sender}
}

// open starts one live Claude chat and returns its instance and context.
func (r *routingRun) open(chat, title string) (string, string) {
	r.t.Helper()
	return messagesTypedChat(r.t, r.f, r.f.other, routingClaude, chat, title)
}

// closed leaves one Claude chat retained with no live inbox.
func (r *routingRun) closed(chat, title string) string {
	r.t.Helper()
	instance, context := r.open(chat, title)
	// The retained-chat listing reads the registered parties, as in
	// TestMessagesRetainedChatDiscoverySurvivesHelperExitAndKeepsMessagePermit.
	r.f.run.d.roleDecode = func([]byte, string) (bool, error) { return false, nil }
	if err := r.f.run.d.attachApplicationV3(r.f.run.ctx, registration1459Decoder); err != nil {
		r.t.Fatal(err)
	}
	if err := r.f.run.d.refreshMessageParties(r.f.run.ctx); err != nil {
		r.t.Fatal(err)
	}
	pin, err := r.f.other.call.RetainProcess()
	if err != nil {
		r.t.Fatal(err)
	}
	_, subject, session, _, err := nativeInboxPeer(pin, time.Now())
	pin.Close()
	if err != nil {
		r.t.Fatal(err)
	}
	r.f.run.d.withdrawInSession(r.f.run.ctx, subject, session, routingClaude, instance)
	return context
}

func (r *routingRun) prepare(context string) msg.PrepareResult {
	r.t.Helper()
	out, err := r.sender.Prepare(r.si, "source", msg.PrepareRequest{Receiver: "app:" + routingClaude, Context: context, Body: "Please review the plan."})
	if err != nil {
		r.t.Fatal(err)
	}
	return out
}

func (r *routingRun) send(request msg.SendRequest) msg.SendResult {
	r.t.Helper()
	out, err := r.sender.Send(r.si, "source", request)
	if err != nil {
		r.t.Fatal(err)
	}
	return out
}

// messagesBaseListing is the authority-filtered listing before the disclosure
// projection of the public InboxesList: every reachable chat with its row.
// Tests of reach, discovery and permission read it; disclosure is tested
// through InboxesList below.
func messagesBaseListing(r *messagesReceiver, query msg.InboxQuery) (msg.InboxPage, error) {
	if query.PeerKey != "" || query.Receiver != "" || query.PairingEpoch != "" {
		return r.InboxesList(query)
	}
	return r.inboxesList(query.Cursor), nil
}

func routingContexts(rows []msg.Inbox) map[string]bool {
	contexts := map[string]bool{}
	for _, row := range rows {
		contexts[row.Context] = true
	}
	return contexts
}

// routingChoiceContexts lists a chat_required answer's choices in order.
func routingChoiceContexts(t *testing.T, out msg.PrepareResult) []string {
	t.Helper()
	if out.Outcome != msg.OutcomeInvalid || out.Reason != messageChatRequired || out.SendRequest != nil {
		t.Fatal("a name alone did not answer chat_required", out)
	}
	var contexts []string
	for _, choice := range out.Choices {
		contexts = append(contexts, choice.Context)
	}
	return contexts
}

// A closed chat stays known and reachable: a name alone lists it, an explicit
// context reaches it, and no_reachable_chat means the program has no known
// chat.
func TestMessagesProgramOnlySendListsClosedKnownChats(t *testing.T) {
	r := newRoutingRun(t)
	if out := r.prepare(""); out.Outcome != msg.OutcomeUnavailable || out.Reason != messageNoReachableChat || out.SendRequest != nil {
		t.Fatal("a program without a known chat", out)
	}
	closedOne := r.closed("closed-one", "Old taxes")
	closedTwo := r.closed("closed-two", "Old holiday")
	if listed := routingContexts(r.prepare("").Choices); len(listed) != 2 || !listed[closedOne] || !listed[closedTwo] {
		t.Fatal("closed chats are not listed as choices", listed)
	}
	if explicit := r.prepare(closedOne); explicit.Outcome != msg.OutcomePage || explicit.SendRequest == nil || explicit.SendRequest.Context != closedOne || explicit.ChatTitle != "Old taxes" {
		t.Fatal("explicit closed chat lost", explicit)
	}
}

// A prepared chat stays the destination when a second chat opens before the
// send, and a retry answers the original result.
func TestMessagesPreparedChatStaysWhenAnotherOpens(t *testing.T) {
	r := newRoutingRun(t)
	r.closed("closed-one", "Old taxes")
	_, live := r.open("live-one", "Pictures")
	prepared := r.prepare(live)
	if prepared.Outcome != msg.OutcomePage || prepared.SendRequest == nil || prepared.SendRequest.Context != live || prepared.ChatTitle != "Pictures" {
		t.Fatal("the named chat was not prepared", prepared)
	}
	_, second := r.open("live-two", "Reports")
	sent := r.send(*prepared.SendRequest)
	if sent.Outcome != msg.OutcomeSent || sent.Context != live || sent.ChatTitle != "Pictures" || sent.MessageID == "" {
		t.Fatal("send did not reach and name the prepared chat", sent)
	}
	retry := r.send(*prepared.SendRequest)
	if retry.Outcome != msg.OutcomeSent || retry.MessageID != sent.MessageID || retry.Context != live || retry.ChatTitle != "Pictures" {
		t.Fatal("retry re-resolved", sent, retry)
	}
	if second == live {
		t.Fatal("two chats share one context")
	}
}

// setDirectoryClock replaces the directory's clock under its lock, which the
// inbox watch reads it under.
func setDirectoryClock(d *applicationDirectory, now func() time.Time) {
	d.mu.Lock()
	d.now = now
	d.mu.Unlock()
}

// With no exchange, choices list the chat seen last first, and a renewal
// counts as activity.
func TestMessagesProgramOnlyChoicesFollowLatestActivity(t *testing.T) {
	r := newRoutingRun(t)
	clock := r.f.run.d.now
	var offset atomic.Int64
	setDirectoryClock(r.f.run.d, func() time.Time { return clock().Add(time.Duration(offset.Load())) })
	firstInstance, first := messagesTypedChatAt(t, r.f, r.f.other, routingClaude, "live-one", "Pictures", "first-source")
	offset.Add(int64(time.Second))
	_, second := r.open("live-two", "Reports")
	if got := routingChoiceContexts(t, r.prepare("")); len(got) != 2 || got[0] != second {
		t.Fatal("the latest chat is not first", got)
	}
	offset.Add(int64(time.Second))
	if renewed, err := r.f.other.InboxOpenChat(firstInstance, "first-source", "", msg.ChatBinding{ChatID: "live-one", ChatTitle: "Pictures", SourceInstance: firstInstance}); err != nil || renewed.Outcome != msg.OutcomeOpened {
		t.Fatal(renewed, err)
	}
	if got := routingChoiceContexts(t, r.prepare("")); len(got) != 2 || got[0] != first {
		t.Fatal("a renewal did not count as activity", got)
	}
}

func TestMessagesProgramOnlyTiesBreakByContext(t *testing.T) {
	r := newRoutingRun(t)
	opened := r.f.run.d.now()
	setDirectoryClock(r.f.run.d, func() time.Time { return opened })
	_, a := r.open("tie-a", "A")
	_, b := r.open("tie-b", "B")
	if got := routingChoiceContexts(t, r.prepare("")); len(got) != 2 || got[0] != min(a, b) {
		t.Fatal("tie order", got)
	}
}

func TestMessagesAmbiguousChoicesAreBounded(t *testing.T) {
	rows := make([]msg.Inbox, 12)
	for i := range rows {
		rows[i] = msg.Inbox{Context: "c" + string(rune('a'+i)), LastSeenUnixMs: int64(i)}
	}
	choices := messageAmbiguousChoices(rows)
	if len(choices) != 8 || choices[0].LastSeenUnixMs != 11 || choices[7].LastSeenUnixMs != 4 {
		t.Fatal("choices are not the 8 most recent first", choices)
	}
}

// The listing shows every chat of a permitted program by title, and marks
// last_exchanged_unix_ms only on the chat that exchanged a message.
func TestMessagesInboxesListShowsEveryPermittedChat(t *testing.T) {
	r := newRoutingRun(t)
	_, pictures := r.open("live-one", "Pictures")
	r.open("live-two", "Reports")
	r.closed("closed-one", "Old taxes")
	prepared := r.prepare(pictures)
	if prepared.SendRequest == nil {
		t.Fatal(prepared)
	}
	if sent := r.send(*prepared.SendRequest); sent.Outcome != msg.OutcomeSent {
		t.Fatal(sent)
	}
	page, err := r.f.reader.InboxesList(msg.InboxQuery{})
	if err != nil || page.Outcome != msg.OutcomePage {
		t.Fatal(page, err)
	}
	titles := map[string]int64{}
	for _, row := range page.Inboxes {
		if row.Program == "app:"+routingClaude {
			titles[row.ChatTitle] = row.LastExchangedUnixMs
		}
	}
	if len(titles) != 3 || titles["Pictures"] == 0 || titles["Reports"] != 0 || titles["Old taxes"] != 0 || len(page.OtherChats) != 0 {
		t.Fatal("listing", titles, page.OtherChats)
	}
}

func TestMessagesListingRechecksSharedGrantBeforeReturning(t *testing.T) {
	r := newRoutingRun(t)
	r.open("live-one", "Pictures")
	r.open("live-two", "Reports")
	r.closed("closed-one", "Old taxes")
	observer, outcome := r.f.reader.messageObserver("")
	if observer == nil {
		t.Fatal(outcome)
	}
	defer observer.pin.Close()
	// Discovery starts after collecting the live rows. Withdraw their
	// shared grant inside this single snapshot, before disclosure.
	revoked := false
	r.f.run.d.messageAttachWarm = func(context.Context, []string) bool {
		if err := r.f.reader.host.messageRights.policy.Set(r.f.self, ActionApplicationMessage, "app:"+routingClaude, false); err != nil {
			t.Fatal(err)
		}
		revoked = true
		return true
	}
	rows, _, names, _, err := observer.inboxNamedSnapshot()
	if !revoked || err == nil || len(rows) != 0 || len(names) != 0 {
		t.Fatalf("shared grant revoked=%v rows=%v err=%v", revoked, rows, err)
	}
}

func TestMessagesReceiptTitleUsesAuthorizedSiblingsWithoutDiscovery(t *testing.T) {
	r := newRoutingRun(t)
	r.closed("retained-fixture", "Other")
	_, target := r.open("live-duplicate-one", "Pictures")
	r.open("live-duplicate-two", "Pictures")
	prepared := r.prepare(target)
	if prepared.Outcome != msg.OutcomePage || prepared.SendRequest == nil || prepared.ChatTitle == "Pictures" || prepared.ChatTitle == "" {
		t.Fatalf("expected a disambiguated title: %+v", prepared)
	}
	var warm atomic.Int32
	r.f.run.d.messageAttachWarm = func(context.Context, []string) bool { warm.Add(1); return true }
	result := r.send(*prepared.SendRequest)
	if result.Outcome != msg.OutcomeSent || result.Context != target || result.ChatTitle != prepared.ChatTitle || warm.Load() != 0 {
		t.Fatalf("receipt changed accepted destination or warmed discovery: %+v, warm=%d", result, warm.Load())
	}
	if err := r.f.reader.host.messageRights.policy.Set(r.f.self, ActionApplicationMessage, "app:"+routingClaude, false); err != nil {
		t.Fatal(err)
	}
	replayed := r.send(*prepared.SendRequest)
	if replayed.Outcome != msg.OutcomeSent || replayed.MessageID != result.MessageID || replayed.Context != target || replayed.ChatTitle != "" || warm.Load() != 0 {
		t.Fatalf("receipt replay disclosed a revoked title or changed acceptance: %+v, warm=%d", replayed, warm.Load())
	}
}
