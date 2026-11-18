package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	cas "github.com/openabstractions/abstraction-cas/go"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/nativecli"
)

const (
	launcherTestAccount  = "person"
	launcherTestProgram  = "kept-opencode-helper"
	launcherTestBox      = "box:opencode/0123456789abcdef"
	launcherTestOtherBox = "box:opencode/fedcba9876543210"
)

// openCodeBoxPairing makes OpenCode's connector a roster connector of the
// box app opencode, as OpenCode's own box registration proves it in a
// runtime, until the test ends.
func openCodeBoxPairing(t *testing.T) {
	saved := catalogueBoxOf
	catalogueBoxOf = func(helper string) (string, bool) {
		if helper == messageRosterHelper {
			return "opencode", true
		}
		return saved(helper)
	}
	t.Cleanup(func() { catalogueBoxOf = saved })
}

func TestBoxedLauncherRosterKeepsLegacyReplacementCustody(t *testing.T) {
	ctx := t.Context()
	s, err := openMessageStore(t.TempDir(), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	const account, program, box = launcherTestAccount, launcherTestProgram, launcherTestBox
	const vendor = "legacy vendor chat"
	original, err := s.ensureLauncherChatForOpen(ctx, account, program, box, vendor)
	if err != nil {
		t.Fatal(err)
	}
	keep := strings.Repeat("12", 24)
	fresh, err := s.ensureAdmittedLauncherChatForOpen(ctx, account, program, box, vendor, messageChatAdmission{Identity: keep})
	if err != nil || fresh != nativecli.LegacyChatReplacement(original) {
		t.Fatal("boxed chat replacement", original, fresh, err)
	}
	if _, err := s.launcherDeliveryTarget(ctx, account, program, original); !errors.Is(err, errMessageChatRetired) {
		t.Fatal("original remained a delivery target", err)
	}
	path := s.launcherRosterPath(account, program)
	readPrevious := func() messageLauncherRoster {
		t.Helper()
		raw, err := cas.ReadLimitContext(ctx, path, messageLauncherRosterLimit)
		if err != nil {
			t.Fatal(err)
		}
		roster, err := s.decodeLauncherRoster(raw, account, program)
		if err != nil || len(roster.Chats) != 0 || roster.Retired[original].Box != box || roster.Retired[fresh].Box != "" {
			t.Fatal("previous runtime cannot read the retired original", roster, err)
		}
		return roster
	}
	previous := readPrevious()
	// A previous runtime may restore its v1 row while rolled back. The
	// current reader must still recognize the private replacement custody.
	delete(previous.Retired, original)
	previous.Chats[original] = messageLauncherChat{VendorChat: vendor, Box: box, Seen: s.now().UnixMilli()}
	if err := cas.ChangeLimitContext(ctx, path, messageLauncherRosterLimit, func([]byte) ([]byte, error) {
		return json.Marshal(previous)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.launcherDeliveryTarget(ctx, account, program, original); !errors.Is(err, errMessageChatRetired) {
		t.Fatal("previous writer revived the archive in the current runtime", err)
	}
	if got, err := s.ensureAdmittedLauncherChatForOpen(ctx, account, program, box, vendor, messageChatAdmission{Identity: keep}); err != nil || got != fresh {
		t.Fatal("replacement failed after rollback", got, err)
	}
	previous = readPrevious()
	// An interrupted predecessor retirement keeps its pending queue drain.
	previous.Retired[original] = messageRetiredLauncherChat{Box: box, Pending: true}
	if err := cas.ChangeLimitContext(ctx, path, messageLauncherRosterLimit, func([]byte) ([]byte, error) {
		return json.Marshal(previous)
	}); err != nil {
		t.Fatal(err)
	}
	if current, err := s.launcherRoster(ctx, account, program); err != nil || !current.Retired[original].Pending {
		t.Fatal("replacement hid predecessor's pending archive", current, err)
	}
	if err := s.settleLauncherRetirements(ctx, account, program, box); err != nil {
		t.Fatal(err)
	}
	if readPrevious().Retired[original].Pending {
		t.Fatal("predecessor's pending archive was not settled")
	}
	chats := []messageRetainedChat{{VendorChat: vendor, Title: "Same host chat"}}
	if kept, retired, err := s.reconcileAdmittedLauncherRoster(ctx, account, program, box, keep, chats, true); err != nil || kept != 1 || retired != 0 {
		t.Fatal("roster did not retain the replacement", kept, retired, err)
	}
	claim := &msg.ChatBinding{ChatID: vendor, ChatTitle: "Same host chat"}
	if got, err := s.contextForAdmittedChatScope(ctx, account, program, vendor, box, keep, claim); err != nil || got != fresh {
		t.Fatal("boxed native claim did not bind the replacement", got, err)
	}
	if _, err := s.ensureAdmittedLauncherChatForOpen(ctx, account, program, box, vendor, messageChatAdmission{Identity: strings.Repeat("34", 24)}); !errors.Is(err, errMessageChatEnrollmentChanged) {
		t.Fatal("new Keep acquired the existing replacement", err)
	}
	if kept, retired, err := s.reconcileAdmittedLauncherRoster(ctx, account, program, box, keep, nil, true); err != nil || kept != 0 || retired != 1 {
		t.Fatal("complete reconciliation did not retire the replacement", kept, retired, err)
	}
	if err := s.settleLauncherRetirements(ctx, account, program, box); err != nil {
		t.Fatal(err)
	}
	if _, err := s.launcherDeliveryTarget(ctx, account, program, fresh); !errors.Is(err, errMessageChatRetired) {
		t.Fatal("retired replacement remained routable", err)
	}
	readPrevious()
}

func TestBoxedLauncherRosterSeparatesExactCustody(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	now := time.Now()
	clock := func() time.Time { return now }
	s, err := openMessageStore(root, clock)
	if err != nil {
		t.Fatal(err)
	}
	const account, program = launcherTestAccount, launcherTestProgram
	const boxA, boxB = launcherTestBox, launcherTestOtherBox

	ordinary := &msg.ChatBinding{ChatID: "ordinary", ChatTitle: "Ordinary"}
	oldName, err := s.contextForChat(ctx, account, program, ordinary.ChatID, ordinary)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.contextForChat(ctx, account, program, "legacy-minimal"); err != nil {
		t.Fatal(err)
	}
	for _, vendor := range []string{ordinary.ChatID, "legacy-minimal"} {
		_, _, err := s.reconcileLauncherRoster(ctx, account, program, boxA, []messageRetainedChat{{VendorChat: vendor}}, false)
		if !errors.Is(err, errMessageRosterConflict) {
			t.Fatalf("ordinary %q was captured: %v", vendor, err)
		}
	}

	chat := messageRetainedChat{VendorChat: "vendor-chat-unique-value", Title: "retained-launcher-unique-title"}
	name := s.chatContextName(account, program, chat.VendorChat)
	claim := &msg.ChatBinding{ChatID: chat.VendorChat, ChatTitle: chat.Title}
	for _, box := range []string{"", "box:opencode"} {
		_, _, err := s.reconcileLauncherRoster(ctx, account, program, box, []messageRetainedChat{chat}, false)
		if !errors.Is(err, errMessageRosterConflict) {
			t.Fatalf("unproved scope %q wrote a roster: %v", box, err)
		}
		if _, err := s.contextForAdmittedChatScope(ctx, account, program, chat.VendorChat, box, "", claim); !errors.Is(err, errMessageRosterConflict) {
			t.Fatalf("unproved scope %q bound an ordinary row: %v", box, err)
		}
	}
	if _, err := s.contextForAdmittedChatScope(ctx, account, program, chat.VendorChat, boxA, "", claim); !errors.Is(err, errMessageChatRetired) {
		t.Fatalf("box without a roster could bind: %v", err)
	}
	if kept, retired, err := s.reconcileLauncherRoster(ctx, account, program, boxA, []messageRetainedChat{chat}, true); err != nil || kept != 1 || retired != 0 {
		t.Fatalf("first roster: %d kept, %d retired, %v", kept, retired, err)
	}
	if _, _, err := s.reconcileLauncherRoster(ctx, account, program, boxB, []messageRetainedChat{chat}, false); !errors.Is(err, errMessageRosterConflict) {
		t.Fatalf("second box captured first box's key: %v", err)
	}
	other := messageRetainedChat{VendorChat: "other"}
	if _, _, err := s.reconcileLauncherRoster(ctx, account, program, boxB, []messageRetainedChat{other}, true); err != nil {
		t.Fatal(err)
	}
	otherName := s.chatContextName(account, program, other.VendorChat)
	if err := s.checkLauncherBinding(ctx, account, program, otherName, boxB); err != nil {
		t.Fatal(err)
	}
	if err := s.checkLauncherBinding(ctx, account, program, otherName, boxA); !errors.Is(err, errMessageRosterConflict) {
		t.Fatalf("first box read second box's row: %v", err)
	}
	if err := s.checkLauncherBinding(ctx, "another-account", program, name, boxA); !errors.Is(err, errMessageChatRetired) {
		t.Fatalf("another account used the original locator: %v", err)
	}
	row, err := s.launcherDeliveryTarget(ctx, "another-account", program, name)
	if err != nil || row.Box != "" {
		t.Fatalf("another account saw the original row: %+v %v", row, err)
	}
	if _, err := s.contextForChat(ctx, account, program, chat.VendorChat, claim); !errors.Is(err, errMessageRosterConflict) {
		t.Fatalf("ordinary path claimed a boxed key: %v", err)
	}
	if _, err := s.contextForAdmittedChatScope(ctx, account, program, chat.VendorChat, boxB, "", claim); !errors.Is(err, errMessageRosterConflict) {
		t.Fatalf("wrong box claimed the scoped key: %v", err)
	}
	if bound, err := s.contextForAdmittedChatScope(ctx, account, program, chat.VendorChat, boxA, "", claim); err != nil || bound != name {
		t.Fatal(bound, err)
	}
	if _, ok := s.rememberedChatContext(account, program, chat.VendorChat, claim); ok {
		t.Fatal("ordinary path reused a boxed memo")
	}
	if _, ok := s.rememberChatContext(account, program, chat.VendorChat, boxB, "", claim); ok {
		t.Fatal("wrong box reused a boxed memo")
	}
	now = now.Add(messageChatSeenCheckpoint + time.Second)
	if bound, ok := s.rememberChatContext(account, program, chat.VendorChat, boxA, "", claim); !ok || bound != name {
		t.Fatal(bound, ok)
	}
	if err := s.checkpointChatSeen(ctx, account, program, chat.VendorChat); err != nil {
		t.Fatal(err)
	}
	// A discarded development layout stored this title in a second file.
	// Neither active reads nor ordinary scans may use that file now.
	obsolete := filepath.Join(s.dir, "sequences", "boxed-chat-"+s.chatKey(account, program, chat.VendorChat)+".json")
	if _, err := os.Stat(obsolete); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("boxed binding wrote a second record: %v", err)
	}
	if err := os.WriteFile(obsolete, []byte("discarded test sidecar title"), 0600); err != nil {
		t.Fatal(err)
	}
	s, err = openMessageStore(root, clock)
	if err != nil {
		t.Fatal(err)
	}
	row, err = s.launcherDeliveryTarget(ctx, account, program, name)
	if err != nil || row.Box != boxA || row.Title != chat.Title || row.Seen != now.UnixMilli() {
		t.Fatal(row, err)
	}
	// Live boxed rows are retained chats a permitted sender reaches (ruling
	// 2026-11-29 retained chats, items 4 and 6). Each keeps its box and
	// never starts outside it.
	retainedRows, err := s.retainedChats(ctx, account, program)
	if err != nil || len(retainedRows) != 3 {
		t.Fatal(retainedRows, err)
	}
	for _, row := range retainedRows {
		want := map[string]string{oldName: "", name: boxA, otherName: boxB}
		box, known := want[row.Context]
		if !known || row.LauncherBox != box || row.Context == name && (row.Title != chat.Title || row.Chat != chat.VendorChat) {
			t.Fatalf("retained row %+v", row)
		}
	}
	if kept, retired, err := s.reconcileLauncherRoster(ctx, account, program, boxB, nil, true); err != nil || kept != 0 || retired != 1 {
		t.Fatalf("second box retirement: %d kept, %d retired, %v", kept, retired, err)
	}
	if err := s.settleLauncherRetirements(ctx, account, program, boxB); err != nil {
		t.Fatal(err)
	}
	if err := s.checkLauncherBinding(ctx, account, program, name, boxA); err != nil {
		t.Fatalf("second box changed first custody: %v", err)
	}
	if _, err := s.contextForAdmittedChatScope(ctx, account, program, chat.VendorChat, boxA, "", claim); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.reconcileLauncherRoster(ctx, account, program, boxA, nil, true); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.rememberChatContext(account, program, chat.VendorChat, boxA, "", claim); ok {
		t.Fatal("archive retained the native memo")
	}
	if err := s.checkpointChatSeen(ctx, account, program, chat.VendorChat); err != nil {
		t.Fatal(err)
	}
	if err := s.settleLauncherRetirements(ctx, account, program, boxA); err != nil {
		t.Fatal(err)
	}
	s, err = openMessageStore(root, clock)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(s.launcherRosterPath(account, program))
	if err != nil || bytes.Contains(raw, []byte(chat.Title)) || bytes.Contains(raw, []byte(chat.VendorChat)) {
		t.Fatalf("archived roster still held chat metadata: %v", err)
	}
	if _, err := s.launcherDeliveryTarget(ctx, account, program, name); !errors.Is(err, errMessageChatRetired) {
		t.Fatalf("archived delivery lookup fell back to earlier data: %v", err)
	}
	if _, err := s.contextForAdmittedChatScope(ctx, account, program, chat.VendorChat, boxA, "", claim); !errors.Is(err, errMessageChatRetired) {
		t.Fatalf("archived scoped binding fell back to earlier data: %v", err)
	}
	if _, err := s.contextForChat(ctx, account, program, chat.VendorChat, claim); !errors.Is(err, errMessageChatRetired) {
		t.Fatalf("archived ordinary binding fell back to earlier data: %v", err)
	}
}

func TestBoxedLauncherOpenAddsOnlyAFreshRow(t *testing.T) {
	ctx := t.Context()
	s, err := openMessageStore(t.TempDir(), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	const account, program, box = launcherTestAccount, launcherTestProgram, launcherTestBox
	const vendorChat = "fresh boxed chat"
	if _, err := s.ensureLauncherChatForOpen(ctx, account, program, "", vendorChat); !errors.Is(err, errMessageRosterConflict) {
		t.Fatalf("Open without a proved box wrote a row: %v", err)
	}
	name, err := s.ensureLauncherChatForOpen(ctx, account, program, box, vendorChat)
	if err != nil || name != s.chatContextName(account, program, vendorChat) {
		t.Fatal(name, err)
	}
	if err := s.checkLauncherBinding(ctx, account, program, name, box); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ensureLauncherChatForOpen(ctx, account, program, launcherTestOtherBox, vendorChat); !errors.Is(err, errMessageRosterConflict) {
		t.Fatalf("another box used the Open row: %v", err)
	}
	chats := []messageRetainedChat{{VendorChat: vendorChat, Title: "Roster title"}}
	if _, _, err := s.reconcileLauncherRoster(ctx, account, program, box, chats, true); err != nil {
		t.Fatal(err)
	}
	if replay, err := s.ensureLauncherChatForOpen(ctx, account, program, box, vendorChat); replay != name || err != nil {
		t.Fatal(replay, err)
	}
	row, err := s.launcherDeliveryTarget(ctx, account, program, name)
	if err != nil || row.Title != chats[0].Title {
		t.Fatal(row, err)
	}
	if _, _, err := s.reconcileLauncherRoster(ctx, account, program, box, nil, true); err != nil {
		t.Fatal(err)
	}
	if err := s.settleLauncherRetirements(ctx, account, program, box); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ensureLauncherChatForOpen(ctx, account, program, box, vendorChat); !errors.Is(err, errMessageChatRetired) {
		t.Fatalf("Open silently restored an archived row: %v", err)
	}
	if _, _, err := s.reconcileLauncherRoster(ctx, account, program, box, chats, true); err != nil {
		t.Fatal(err)
	}
	if reopened, err := s.ensureLauncherChatForOpen(ctx, account, program, box, vendorChat); err != nil || reopened != name {
		t.Fatal(reopened, err)
	}
}

func TestBoxedLauncherRetirementKeepsUnopenedLocatorIsolatedAfterRestart(t *testing.T) {
	openCodeBoxPairing(t)
	ctx := t.Context()
	s, _, origin, request := messagesStoreFixture(t)
	root, clock := filepath.Dir(s.dir), s.now
	const account, program, box = launcherTestAccount, launcherTestProgram, launcherTestBox
	origin.Account = account
	chats := []messageRetainedChat{{VendorChat: "first"}, {VendorChat: "archive"}}
	if kept, retired, err := s.reconcileLauncherRoster(ctx, account, program, box, chats, true); err != nil || kept != 2 || retired != 0 {
		t.Fatal(kept, retired, err)
	}
	name := s.chatContextName(account, program, "archive")
	request.To, request.Context = "app:"+messageRosterHelper, name
	request.Body, request.IdempotencyKey = "waiting for the closed chat", "original"
	sent := s.accept(ctx, origin, program, request, false, "")
	if sent.Outcome != msg.OutcomeSent {
		t.Fatal(sent)
	}
	if kept, retired, err := s.reconcileLauncherRoster(ctx, account, program, box, chats[:1], false); err != nil || kept != 2 || retired != 0 {
		t.Fatalf("partial set removed a row: %d %d %v", kept, retired, err)
	}
	if kept, retired, err := s.reconcileLauncherRoster(ctx, account, program, box, chats[:1], true); err != nil || kept != 1 || retired != 1 {
		t.Fatalf("complete set: %d %d %v", kept, retired, err)
	}
	if _, _, err := s.reconcileLauncherRoster(ctx, account, program, box, chats, true); !errors.Is(err, errMessageRosterPending) {
		t.Fatalf("pending key was reused: %v", err)
	}

	// Recover the archive mark in a new store before the launcher's retry.
	s, err := openMessageStore(root, clock)
	if err != nil {
		t.Fatal(err)
	}
	r, key, err := s.readByID(ctx, sent.MessageID)
	if err != nil || r == nil || r.ExpiresUnixMs != request.ExpiresUnixMs {
		t.Fatal(r, err)
	}
	// Even an earlier incoming snapshot's permit cannot hand out a body.
	page := s.bodyPage(ctx, account, program, name, "earlier-owner", "", map[string]string{key: r.Token})
	if page.Outcome != msg.OutcomePage || len(page.Messages) != 0 {
		t.Fatalf("archived body exposed: %+v", page)
	}
	archived, err := s.finishRetiringMessage(ctx, key, r, &request)
	if err != nil || archived == nil || !archived.Refused || archived.Delivery == nil || archived.Delivery.Reason != msg.UndeliveredReasonReceiverGone {
		t.Fatal(archived, err)
	}
	for range 2 {
		if err := s.settleLauncherRetirements(ctx, account, program, box); err != nil {
			t.Fatal(err)
		}
	}
	refs, err := s.messageEventCandidates(ctx, origin, s.stateEventCheckFor(origin))
	if err != nil || len(refs) != 1 {
		t.Fatal(refs, err)
	}
	header, err := msg.DecodeHeader([]byte(refs[0].DeliveryReport))
	if err != nil || header.MessageID != sent.MessageID || header.Undelivered == nil ||
		*header.Undelivered != msg.UndeliveredReasonReceiverGone || header.Count == nil || *header.Count != 1 {
		t.Fatal(header, err)
	}
	incoming, err := s.queueCandidates(ctx, account, program, name)
	if err != nil || len(incoming) != 0 {
		t.Fatal(incoming, err)
	}

	s, err = openMessageStore(root, clock)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.contextForChat(ctx, account, program, "archive"); !errors.Is(err, errMessageChatRetired) {
		t.Fatalf("unopened archive fell into ordinary scope: %v", err)
	}
	if _, _, err := s.reconcileLauncherRoster(ctx, account, program, launcherTestOtherBox, chats[1:], true); !errors.Is(err, errMessageRosterConflict) {
		t.Fatalf("unopened archive transferred to another box: %v", err)
	}
	if _, err := s.launcherDeliveryTarget(ctx, account, program, name); !errors.Is(err, errMessageChatRetired) {
		t.Fatalf("archived locator returned to the live roster: %v", err)
	}
	if replay := s.accept(ctx, origin, program, request, false, ""); replay.Outcome != msg.OutcomeSent || replay.MessageID != sent.MessageID {
		t.Fatalf("original receipt changed after archive: %+v", replay)
	}
	request.IdempotencyKey = "fresh"
	if fresh := s.accept(ctx, origin, program, request, false, ""); fresh.Outcome != msg.OutcomeUnavailable || fresh.Reason != "receiver_gone" {
		t.Fatalf("archived chat still accepted a send: %+v", fresh)
	}
	if held := s.accept(ctx, origin, program, request, true, ""); held.Outcome != msg.OutcomeUnavailable || held.Reason != "session_unknown" {
		t.Fatalf("held send revealed the archived row: %+v", held)
	}
	reply := request
	reply.Kind, reply.ReplyTo, reply.IdempotencyKey = msg.KindReply, sent.MessageID, "held-reply"
	if held := s.acceptReply(ctx, origin, program, reply, true, "", &messageReplyTarget{key: key, token: r.Token}); held.Outcome != msg.OutcomeUnavailable || held.Reason != "session_unknown" {
		t.Fatalf("held reply revealed the archived row: %+v", held)
	}
	if kept, retired, err := s.reconcileLauncherRoster(ctx, account, program, box, chats, true); err != nil || kept != 2 || retired != 0 {
		t.Fatalf("same box could not restore a settled chat: %d %d %v", kept, retired, err)
	}
	request.Body = "after restoration"
	if fresh := s.accept(ctx, origin, program, request, false, ""); fresh.Outcome != msg.OutcomeSent || fresh.MessageID == sent.MessageID {
		t.Fatalf("restored chat did not accept a new send: %+v", fresh)
	}
}

func TestBoxedLauncherArchiveFencesAnUnpublishedAcceptance(t *testing.T) {
	t.Run("permitted", func(t *testing.T) {
		testBoxedLauncherArchiveFencesUnpublishedAcceptance(t, false, "receiver_gone")
	})
	t.Run("held", func(t *testing.T) {
		testBoxedLauncherArchiveFencesUnpublishedAcceptance(t, true, "session_unknown")
	})
}

func testBoxedLauncherArchiveFencesUnpublishedAcceptance(t *testing.T, held bool, reason string) {
	t.Helper()
	ctx, cancel := runtimeTestContext(t, t.Context())
	defer cancel()
	s, _, origin, request := messagesStoreFixture(t)
	const account, program, box = launcherTestAccount, launcherTestProgram, launcherTestBox
	origin.Account = account
	if _, _, err := s.reconcileLauncherRoster(ctx, account, program, box, []messageRetainedChat{{VendorChat: "chat"}}, true); err != nil {
		t.Fatal(err)
	}
	name := s.chatContextName(account, program, "chat")
	request.To, request.Context = "app:"+messageRosterHelper, name
	request.Body, request.IdempotencyKey = "reserved during archive", "racing"
	reserved, release := make(chan struct{}), make(chan struct{})
	s.boundary = func(boundary string) error {
		if boundary != "reserved" {
			return nil
		}
		close(reserved)
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	result := make(chan msg.SendResult, 1)
	go func() { result <- s.accept(ctx, origin, program, request, held, "") }()
	select {
	case <-reserved:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if _, _, err := s.reconcileLauncherRoster(ctx, account, program, box, nil, true); err != nil {
		t.Fatal(err)
	}
	if err := s.settleLauncherRetirements(ctx, account, program, box); err != nil {
		t.Fatal(err)
	}
	close(release)
	select {
	case got := <-result:
		if got.Outcome != msg.OutcomeUnavailable || got.Reason != reason {
			t.Fatalf("racing send returned %+v", got)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if _, found := s.lookupReceipt(ctx, origin, request); found {
		t.Fatal("archive race left a canonical acceptance")
	}
	if refs, err := s.queueCandidates(ctx, account, program, name); err != nil || len(refs) != 0 {
		t.Fatal(refs, err)
	}
}

func TestBoxedLauncherRetirementReportsOnlyAuthorizedArchive(t *testing.T) {
	openCodeBoxPairing(t)
	for _, tc := range []struct {
		name, transition string
		progress         bool
		want             msg.UndeliveredReason
	}{
		{name: "held-drain", want: msg.UndeliveredReasonRefused},
		{name: "held-progress", progress: true, want: msg.UndeliveredReasonRefused},
		{name: "refused", transition: "refuse", want: msg.UndeliveredReasonRefused},
		{name: "released", transition: "release", want: msg.UndeliveredReasonReceiverGone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			s, _, origin, request := messagesStoreFixture(t)
			const account, program, box = launcherTestAccount, launcherTestProgram, launcherTestBox
			origin.Account = account
			chat := messageRetainedChat{VendorChat: "chat"}
			if _, _, err := s.reconcileLauncherRoster(ctx, account, program, box, []messageRetainedChat{chat}, true); err != nil {
				t.Fatal(err)
			}
			request.To = "app:" + messageRosterHelper
			request.Context = s.chatContextName(account, program, chat.VendorChat)
			sent := s.accept(ctx, origin, program, request, true, "")
			if sent.Outcome != msg.OutcomeSent || !sent.AwaitingPermission {
				t.Fatal(sent)
			}
			record, key, err := s.readByID(ctx, sent.MessageID)
			if err != nil || record == nil || !record.Held {
				t.Fatal(record, err)
			}
			if tc.transition != "" {
				if err := s.transitionState(ctx, key, record, tc.transition); err != nil {
					t.Fatal(err)
				}
				state, err := s.currentState(ctx, key, record)
				if err != nil || state.Held || state.Refused != (tc.transition == "refuse") {
					t.Fatalf("stored %s transition: %+v %v", tc.transition, state, err)
				}
			}
			if _, _, err := s.reconcileLauncherRoster(ctx, account, program, box, nil, true); err != nil {
				t.Fatal(err)
			}
			if tc.progress {
				archived, err := s.finishRetiringMessage(ctx, key, record, &request)
				if err != nil || archived == nil || archived.Delivery == nil || archived.Delivery.Reason != tc.want {
					t.Fatal(archived, err)
				}
			}
			if err := s.settleLauncherRetirements(ctx, account, program, box); err != nil {
				t.Fatal(err)
			}
			final, _, err := s.readByID(ctx, sent.MessageID)
			if err != nil || final == nil || final.Token != record.Token || final.ExpiresUnixMs != request.ExpiresUnixMs ||
				!final.Refused || final.Delivery == nil || final.Delivery.State != msg.DeliveryUndelivered || final.Delivery.Reason != tc.want {
				t.Fatal(final, err)
			}
			header, err := msg.DecodeHeader([]byte(final.Delivery.Report))
			if err != nil || header.MessageID != sent.MessageID || header.Undelivered == nil || *header.Undelivered != tc.want {
				t.Fatal(header, err)
			}
			if refs, err := s.queueCandidates(ctx, account, program, request.Context); err != nil || len(refs) != 0 {
				t.Fatal(refs, err)
			}
			replay := s.accept(ctx, origin, program, request, true, "")
			if replay.Outcome != msg.OutcomeSent || replay.MessageID != sent.MessageID || replay.ContextID != sent.ContextID {
				t.Fatalf("original acceptance changed on replay: %+v", replay)
			}
		})
	}
}

// A damaged launcher roster hides only its boxed rows: the program's ordinary
// retained chats stay listed, and no boxed row is invented.
func TestDamagedLauncherRosterKeepsOrdinaryChatsListed(t *testing.T) {
	ctx := t.Context()
	s, err := openMessageStore(t.TempDir(), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	const account, program = launcherTestAccount, launcherTestProgram
	ordinary := &msg.ChatBinding{ChatID: "ordinary", ChatTitle: "Ordinary"}
	name, err := s.contextForChat(ctx, account, program, ordinary.ChatID, ordinary)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.reconcileLauncherRoster(ctx, account, program, launcherTestBox, []messageRetainedChat{{VendorChat: "boxed", Title: "Boxed"}}, true); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.launcherRosterPath(account, program), []byte("damaged"), 0o600); err != nil {
		t.Fatal(err)
	}
	rows, err := s.retainedChats(ctx, account, program)
	if err != nil || len(rows) != 1 || rows[0].Context != name || rows[0].LauncherBox != "" {
		t.Fatalf("retained chats over a damaged roster: %+v %v", rows, err)
	}
}

// A boxed OpenCode chat from a build before enrollment receipts rejoins its
// inbox at its original address when the person kept the helper before any
// launcher row could exist. A Keep made later still archives it behind one
// fresh replacement.
func TestBoxedLegacyLauncherChatRejoinsInboxUnderEarlierKeep(t *testing.T) {
	ctx := t.Context()
	s, _, origin, request := messagesStoreFixture(t)
	const account, program, box = launcherTestAccount, launcherTestProgram, launcherTestBox
	origin.Account = account
	open := func(vendor string) string {
		t.Helper()
		name, err := s.ensureLauncherChatForOpen(ctx, account, program, box, vendor)
		if err != nil {
			t.Fatal(err)
		}
		request.To, request.Context, request.IdempotencyKey = "app:"+messageRosterHelper, name, vendor
		if sent := s.accept(ctx, origin, program, request, false, ""); sent.Outcome != msg.OutcomeSent {
			t.Fatal("note to the legacy boxed chat", sent)
		}
		return name
	}
	kept, later := open("kept chat"), open("later chat")

	keep := strings.Repeat("12", 24)
	earlier := messageChatAdmission{Identity: keep, KeptMs: messageLauncherRosterSince - 1}
	if got, err := s.ensureAdmittedLauncherChatForOpen(ctx, account, program, box, "kept chat", earlier); err != nil || got != kept {
		t.Fatal("legacy boxed chat did not rejoin its address", got, err)
	}
	if refs, err := s.queueCandidates(ctx, account, program, kept); err != nil || len(refs) != 1 {
		t.Fatal("re-admitted boxed chat lost its inbox", refs, err)
	}
	claim := &msg.ChatBinding{ChatID: "kept chat"}
	if got, err := s.contextForAdmittedChatScope(ctx, account, program, "kept chat", box, keep, claim); err != nil || got != kept {
		t.Fatal("boxed claim did not bind the re-admitted chat", got, err)
	}
	other := messageChatAdmission{Identity: strings.Repeat("34", 24), KeptMs: earlier.KeptMs}
	if _, err := s.ensureAdmittedLauncherChatForOpen(ctx, account, program, box, "kept chat", other); !errors.Is(err, errMessageChatEnrollmentChanged) {
		t.Fatal("re-admission did not write the Keep's receipt", err)
	}

	recent := messageChatAdmission{Identity: keep, KeptMs: messageLauncherRosterSince + 1}
	if got, err := s.ensureAdmittedLauncherChatForOpen(ctx, account, program, box, "later chat", recent); err != nil || got != nativecli.LegacyChatReplacement(later) {
		t.Fatal("legacy row under a later Keep was not archived behind a fresh chat", got, err)
	}
}
