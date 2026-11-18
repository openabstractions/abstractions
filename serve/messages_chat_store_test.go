package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	cas "github.com/openabstractions/abstraction-cas/go"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/nativecli"
)

func TestMessagesChatEnrollmentSurvivesReopenAndKeepsEarlierChatTerminal(t *testing.T) {
	s, _, actor, _ := messagesStoreFixture(t)
	ctx := t.Context()
	keep := strings.Repeat("12", 24)
	newKeep := strings.Repeat("34", 24)
	chat := &msg.ChatBinding{ChatID: "previous", ChatTitle: "Kept chat"}
	first, err := s.contextForAdmittedChat(ctx, actor.Account, actor.Program, chat.ChatID, messageChatAdmission{Identity: keep}, chat)
	if err != nil {
		t.Fatal(err)
	}
	reopened, err := openMessageStore(filepath.Dir(s.dir), s.now)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := reopened.contextForAdmittedChat(ctx, actor.Account, actor.Program, chat.ChatID, messageChatAdmission{Identity: keep}, chat); err != nil || got != first {
		t.Fatal("same Keep lost its chat", got, err)
	}
	if got, err := reopened.contextForAdmittedChat(ctx, actor.Account, actor.Program, chat.ChatID, messageChatAdmission{Identity: newKeep}, chat); !errors.Is(err, errMessageChatEnrollmentChanged) || got != "" {
		t.Fatal("new Keep acquired a previous chat", got, err)
	}
	fresh := &msg.ChatBinding{ChatID: "fresh"}
	if got, err := reopened.contextForAdmittedChat(ctx, actor.Account, actor.Program, fresh.ChatID, messageChatAdmission{Identity: newKeep}, fresh); err != nil || got == first {
		t.Fatal("new Keep could not bind a fresh chat", got, err)
	}

	legacy := &msg.ChatBinding{ChatID: "legacy", ChatTitle: "Legacy history"}
	original, err := reopened.contextForChat(ctx, actor.Account, actor.Program, legacy.ChatID, legacy)
	if err != nil {
		t.Fatal(err)
	}
	path := reopened.chatBindingPath(reopened.chatKey(actor.Account, actor.Program, legacy.ChatID))
	before, err := cas.ReadLimitContext(ctx, path, messageChatBindingLimit)
	if err != nil || before == nil {
		t.Fatal("legacy record missing", err)
	}
	replacement := nativecli.LegacyChatReplacement(original)
	if got, err := reopened.contextForAdmittedChat(ctx, actor.Account, actor.Program, legacy.ChatID, messageChatAdmission{Identity: newKeep}, legacy); err != nil || got != replacement {
		t.Fatal("legacy host did not get a fresh chat", got, err)
	}
	after, err := cas.ReadLimitContext(ctx, path, messageChatBindingLimit)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("legacy history changed", err)
	}
	if _, err := reopened.coldResumeForChat(ctx, actor.Account, actor.Program, original); !errors.Is(err, errMessageStartIneligible) {
		t.Fatal("legacy history remained a cold-start target", err)
	}
	if got, err := reopened.contextForAdmittedChat(ctx, actor.Account, actor.Program, legacy.ChatID, messageChatAdmission{Identity: keep}, legacy); !errors.Is(err, errMessageChatEnrollmentChanged) || got != "" {
		t.Fatal("a different Keep acquired the replacement chat", got, err)
	}
	receipt := reopened.chatEnrollmentPath(reopened.chatKey(actor.Account, actor.Program, chat.ChatID))
	if err := cas.ReplaceLimit(receipt, messageChatBindingLimit, []byte(`{"Profile":"damaged"}`)); err != nil {
		t.Fatal(err)
	}
	if got, err := reopened.contextForAdmittedChat(ctx, actor.Account, actor.Program, chat.ChatID, messageChatAdmission{Identity: newKeep}, chat); !errors.Is(err, errMessageChatEnrollmentUnproven) || got != "" {
		t.Fatal("damaged receipt authorized a replacement", got, err)
	}
}

// A legacy chat row has no enrollment receipt. After an update the current
// Keep re-admits a chat OA bound after that Keep, with its inbox, and archives
// an older one behind a single fresh replacement.
func TestMessagesLegacyChatReadmittedAfterKeepAndArchivedBefore(t *testing.T) {
	s, now, actor, request := messagesStoreFixture(t)
	ctx := t.Context()
	bound := *now
	before := &msg.ChatBinding{ChatID: "before-keep", ChatTitle: "Older chat"}
	olderContext, err := s.contextForChat(ctx, actor.Account, actor.Program, before.ChatID, before)
	if err != nil {
		t.Fatal(err)
	}
	keptAt := bound.Add(time.Hour)
	*now = bound.Add(2 * time.Hour)
	after := &msg.ChatBinding{ChatID: "after-keep", ChatTitle: "Newer chat"}
	newerContext, err := s.contextForChat(ctx, actor.Account, actor.Program, after.ChatID, after)
	if err != nil {
		t.Fatal(err)
	}
	sender := actor
	sender.Program, sender.Application = "native-claude", "claude"
	request.To, request.Context, request.ExpiresUnixMs = "app:codex", newerContext, now.Add(6*time.Hour).UnixMilli()
	sent := s.accept(ctx, sender, actor.Program, request, false, "")
	if sent.Outcome != msg.OutcomeSent {
		t.Fatal("message to the legacy chat was not sent", sent)
	}

	// The updated mark answers its update later; KeptRelease holds the Keep.
	keep := strings.Repeat("ab", 24)
	mark := selfMark{RegistrationRevision: keep, Agent: &applicationAgentMark{State: "enrolled",
		AnsweredMs: now.UnixMilli(), KeptRelease: &agentKeptRelease{AnsweredMs: keptAt.UnixMilli()}}}
	admission := messageChatAdmission{Identity: mark.agentEnrollmentIdentity(), KeptMs: mark.agentEnrollmentKeptMs()}
	if admission.Identity != keep || admission.KeptMs != keptAt.UnixMilli() {
		t.Fatal("Keep time not taken from the original Keep", admission)
	}
	*now = bound.Add(3 * time.Hour)
	updated, err := openMessageStore(filepath.Dir(s.dir), s.now)
	if err != nil {
		t.Fatal(err)
	}

	if got, err := updated.contextForAdmittedChat(ctx, actor.Account, actor.Program, before.ChatID, admission, before); err != nil || got != nativecli.LegacyChatReplacement(olderContext) {
		t.Fatal("chat older than the Keep was not archived behind a fresh chat", got, err)
	}
	if got, err := updated.contextForAdmittedChat(ctx, actor.Account, actor.Program, after.ChatID, admission, after); err != nil || got != newerContext {
		t.Fatal("chat newer than the Keep was not re-admitted", got, err)
	}
	refs, err := updated.queueCandidates(ctx, actor.Account, actor.Program, newerContext)
	if err != nil || len(refs) != 1 || refs[0].ID != sent.MessageID {
		t.Fatal("re-admitted chat lost its inbox", refs, err)
	}
	replacement, err := cas.ReadLimitContext(ctx, updated.chatBindingPath("replacement-"+updated.chatKey(actor.Account, actor.Program, after.ChatID)), messageChatBindingLimit)
	if err != nil || replacement != nil {
		t.Fatal("re-admitted chat also opened a replacement", err)
	}
	rows, err := updated.retainedChats(ctx, actor.Account, actor.Program)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.Context == newerContext && row.Archived || row.Context == olderContext && !row.Archived {
			t.Fatal("archive state wrong", row.Context, row.Archived)
		}
	}
	other := messageChatAdmission{Identity: strings.Repeat("cd", 24), KeptMs: keptAt.UnixMilli()}
	if got, err := updated.contextForAdmittedChat(ctx, actor.Account, actor.Program, after.ChatID, other, after); !errors.Is(err, errMessageChatEnrollmentChanged) || got != "" {
		t.Fatal("re-admission did not write the lineage receipt", got, err)
	}
}

func TestMessagesChatAllocationScopesRestartAndResetWithoutReadingVendorIdentity(t *testing.T) {
	s, _, actor, _ := messagesStoreFixture(t)
	ctx := context.Background()
	original, err := s.contextForChat(ctx, actor.Account, actor.Program, "same-host-session")
	if err != nil {
		t.Fatal(err)
	}
	restarted, err := openMessageStore(filepath.Dir(s.dir), s.now)
	if err != nil {
		t.Fatal(err)
	}
	stable, err := restarted.contextForChat(ctx, actor.Account, actor.Program, "same-host-session")
	if err != nil || stable != original || s.ownerNonce != restarted.ownerNonce {
		t.Fatal("restart changed owned address", original, stable, err)
	}
	reset, err := openMessageStore(t.TempDir(), s.now)
	if err != nil {
		t.Fatal(err)
	}
	changed, err := reset.contextForChat(ctx, actor.Account, actor.Program, "same-host-session")
	if err != nil || changed == original || s.ownerNonce == reset.ownerNonce {
		t.Fatal("new store reused a prior owner address", original, changed, err)
	}
	oldVendorHighWater := map[string]string{"same-host-session\x00" + original: "prior-key"}
	if oldVendorHighWater["same-host-session\x00"+changed] != "" {
		t.Fatal("prior vendor high-water suppressed fresh owner context")
	}
	other, err := reset.contextForChat(ctx, actor.Account, actor.Program, "different-host-session")
	if err != nil || other == changed {
		t.Fatal(other, err)
	}
}

func TestMessagesRetainedOwnerWithoutCounterRefusesInsteadOfRestartingOrder(t *testing.T) {
	s, _, actor, _ := messagesStoreFixture(t)
	ctx := context.Background()
	if _, err := s.contextForChat(ctx, actor.Account, actor.Program, "host"); err != nil {
		t.Fatal(err)
	}
	if err := cas.ChangeLimitContext(ctx, s.ownerPath(), 4096, func(raw []byte) ([]byte, error) {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			return nil, err
		}
		delete(fields, "Next")
		return json.Marshal(fields)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.contextForChat(ctx, actor.Account, actor.Program, "host"); err == nil {
		t.Fatal("retained owner silently recreated missing counter")
	}
	if _, err := openMessageStore(filepath.Dir(s.dir), s.now); err == nil {
		t.Fatal("reopen silently recreated missing counter")
	}
}

func TestMessagesDurableChatAssociationKeepsItsExactOpaqueAddress(t *testing.T) {
	s, _, actor, _ := messagesStoreFixture(t)
	ctx := context.Background()
	chat := "retained-host"
	key := messageDigest(actor.Account + "\x00" + actor.Program + "\x00" + chat)
	legacy := "native-11111111111111111111111111111111"
	// A retained owner-created association is custody. An incoming queue or
	// caller-supplied opaque label is never used to manufacture this record.
	path := filepath.Join(s.dir, "sequences", "chat-"+key+".json")
	if err := cas.ChangeLimitContext(ctx, path, 1024, func([]byte) ([]byte, error) {
		return json.Marshal(messageChatBindingRecord{Profile: "messages-chat@1", Owner: s.ownerNonce, Context: legacy})
	}); err != nil {
		t.Fatal(err)
	}
	got, err := s.contextForChat(ctx, actor.Account, actor.Program, chat)
	if err != nil || got != legacy {
		t.Fatal("retained association address was recalculated", got, err)
	}
}

// Two first claims of one chat can finish their writes in one order and their
// memo updates in the other. The memo keeps the later write, which is the
// record on disk, and a renewal with the earlier claim writes it again.
func TestMessagesChatMemoFollowsTheLaterWrite(t *testing.T) {
	s, _, actor, _ := messagesStoreFixture(t)
	ctx := t.Context()
	chat := "raced-chat"
	first := &msg.ChatBinding{ChatID: chat, ChatTitle: "Live chat"}
	second := &msg.ChatBinding{ChatID: chat, ChatTitle: "Discovered chat"}
	firstWritten, releaseFirst := make(chan struct{}), make(chan struct{})
	var once sync.Once
	messageChatWritten = func(r messageChatBindingRecord) {
		if r.Title != first.ChatTitle {
			return
		}
		once.Do(func() {
			close(firstWritten)
			select {
			case <-releaseFirst:
			case <-ctx.Done():
			}
		})
	}
	t.Cleanup(func() { messageChatWritten = nil })
	firstDone := make(chan error, 1)
	go func() {
		_, err := s.contextForChat(ctx, actor.Account, actor.Program, chat, first)
		firstDone <- err
	}()
	select {
	case <-firstWritten:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if _, err := s.contextForChat(ctx, actor.Account, actor.Program, chat, second); err != nil {
		t.Fatal(err)
	}
	close(releaseFirst)
	if err := <-firstDone; err != nil {
		t.Fatal(err)
	}
	stored := func() messageChatBindingRecord {
		t.Helper()
		raw, err := cas.ReadLimitContext(ctx, filepath.Join(s.dir, "sequences", "chat-"+s.chatKey(actor.Account, actor.Program, chat)+".json"), messageChatBindingLimit)
		var r messageChatBindingRecord
		if err == nil {
			err = json.Unmarshal(raw, &r)
		}
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	if got := stored(); got.Title != second.ChatTitle {
		t.Fatal("the later write is not on disk", got)
	}
	if _, err := s.contextForChat(ctx, actor.Account, actor.Program, chat, first); err != nil {
		t.Fatal(err)
	}
	if got := stored(); got.Title != first.ChatTitle {
		t.Fatal("a renewal matched a memo of an overwritten record and wrote nothing", got)
	}
}

// A resumed, forked or compacted host chat gets a new chat ID. When the host's
// own session record names its predecessor, the new chat's first binding
// takes the predecessor's address and waiting messages. A second chat naming
// the same predecessor, or one under another Keep, gets its own address, and
// the predecessor's own later binding gets a fresh one.
func TestMessagesChatContinuesPredecessorInboxOnce(t *testing.T) {
	s, now, actor, request := messagesStoreFixture(t)
	ctx := t.Context()
	keep := messageChatAdmission{Identity: strings.Repeat("ab", 24)}
	bind := func(s *messageStore, admission messageChatAdmission, chat, predecessor string) string {
		t.Helper()
		claim := &msg.ChatBinding{ChatID: chat, ChatTitle: "Release discussion"}
		admission.Predecessor = predecessor
		got, err := s.contextForAdmittedChat(ctx, actor.Account, actor.Program, chat, admission, claim)
		if err != nil {
			t.Fatal("bind", chat, err)
		}
		return got
	}
	address := bind(s, keep, "before-resume", "")
	sender := actor
	sender.Program, sender.Application = "native-claude", "claude"
	request.To, request.Context, request.ExpiresUnixMs = "app:codex", address, now.Add(6*time.Hour).UnixMilli()
	sent := s.accept(ctx, sender, actor.Program, request, false, "")
	if sent.Outcome != msg.OutcomeSent {
		t.Fatal("note to the predecessor was not sent", sent)
	}

	if got := bind(s, keep, "after-resume", "before-resume"); got != address {
		t.Fatal("successor did not take its predecessor's address", got, address)
	}
	refs, err := s.queueCandidates(ctx, actor.Account, actor.Program, address)
	if err != nil || len(refs) != 1 || refs[0].ID != sent.MessageID {
		t.Fatal("successor lost the waiting message", refs, err)
	}
	if got := bind(s, keep, "second-claimant", "before-resume"); got == address {
		t.Fatal("a second chat naming the same predecessor shared its inbox")
	}
	other := messageChatAdmission{Identity: strings.Repeat("cd", 24)}
	if got := bind(s, other, "other-keep", "after-resume"); got == address {
		t.Fatal("a chat under another Keep continued the inbox")
	}
	fresh := bind(s, keep, "before-resume", "")
	if fresh != nativecli.LegacyChatReplacement(address) {
		t.Fatal("the continued chat did not move to its fresh address", fresh)
	}

	restarted, err := openMessageStore(filepath.Dir(s.dir), s.now)
	if err != nil {
		t.Fatal(err)
	}
	if got := bind(restarted, keep, "after-resume", "before-resume"); got != address {
		t.Fatal("successor lost the address after a restart", got)
	}
	rows, err := restarted.retainedChats(ctx, actor.Account, actor.Program)
	if err != nil {
		t.Fatal(err)
	}
	live := map[string]string{}
	for _, row := range rows {
		if !row.Archived {
			if held, ok := live[row.Context]; ok {
				t.Fatal("two live chats share one address", held, row.Chat)
			}
			live[row.Context] = row.Chat
		}
	}
	if live[address] != "after-resume" || live[fresh] != "before-resume" {
		t.Fatal("listing does not show each chat at its own address", live)
	}
}
