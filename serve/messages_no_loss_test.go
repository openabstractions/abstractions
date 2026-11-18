package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

var errMessagesNoLossCrash = errors.New("test crash")

// messagesNoLossReports is the sender's own inbox: the body-free delivery
// reports its event log holds.
func messagesNoLossReports(t *testing.T, s *messageStore, actor messageActor) []*msg.Header {
	t.Helper()
	refs, err := s.messageEventCandidatesLimit(context.Background(), actor, s.stateEventCheckFor(actor), messageActorEventLimit)
	if err != nil {
		t.Fatal(err)
	}
	var out []*msg.Header
	for _, ref := range refs {
		if ref.DeliveryReport == "" {
			continue
		}
		h, err := msg.DecodeHeader([]byte(ref.DeliveryReport))
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, h)
	}
	return out
}

// A runtime that stops at any acceptance boundary leaves either
// no acceptance or one that ends with exactly one terminal report.
func TestMessagesNoLossAcceptCrashEndsTerminalAfterRestart(t *testing.T) {
	boundaries := []string{"id_reserved", "reserved", "before_record", "expiry_linked", "acceptance_route_published", "record_published", "index_published"}
	for _, kind := range []msg.Kind{msg.KindNote, msg.KindQuestion} {
		for _, boundary := range boundaries {
			t.Run(kind.String()+"/"+boundary, func(t *testing.T) {
				s, now, actor, request := messagesStoreFixture(t)
				ctx := context.Background()
				request.Kind = kind
				if kind == msg.KindQuestion {
					request.AnswerByUnixMs = request.ExpiresUnixMs
				}
				s.boundary = func(at string) error {
					if at == boundary {
						return errMessagesNoLossCrash
					}
					return nil
				}
				out := s.accept(ctx, actor, "native-claude", request, false, "")
				restarted, err := openMessageStore(filepath.Dir(s.dir), s.now)
				if err != nil {
					t.Fatal(err)
				}
				key := restarted.key(actor, request.IdempotencyKey)
				*now = now.Add(2 * time.Hour)
				for range 4 {
					if err := restarted.sweepExpiry(ctx); err != nil {
						t.Fatal(err)
					}
				}
				record, err := restarted.readRecord(ctx, key)
				if err != nil {
					t.Fatal(err)
				}
				reports := messagesNoLossReports(t, restarted, actor)
				if record == nil {
					if out.Outcome == msg.OutcomeSent || len(reports) != 0 {
						t.Fatalf("sent %v with no acceptance, reports %v", out, reports)
					}
					return
				}
				if record.Delivery == nil || record.Delivery.State != msg.DeliveryUndelivered || record.Delivery.Reason == "" {
					t.Fatalf("accepted message without a terminal state: outcome %v, record %+v", out.Outcome, record)
				}
				if len(reports) != 1 || reports[0].MessageID != record.ID || reports[0].Undelivered == nil {
					t.Fatalf("sender reports %v for %s", reports, record.ID)
				}
			})
		}
	}
}

// A question the receiver never took gets one
// report whose words name the message and its outcome. A restart rereads the
// notice record and writes no second report or notice.
func TestMessagesNoLossUnansweredReportOnceAcrossRestart(t *testing.T) {
	s, now, actor, request := messagesStoreFixture(t)
	ctx := context.Background()
	request.Kind = msg.KindQuestion
	request.AnswerByUnixMs = request.ExpiresUnixMs
	out := s.accept(ctx, actor, "native-claude", request, false, "")
	if out.Outcome != msg.OutcomeSent {
		t.Fatal(out)
	}
	*now = now.Add(2 * time.Hour)
	if err := s.sweepExpiry(ctx); err != nil {
		t.Fatal(err)
	}
	refs, err := s.messageEventCandidates(ctx, actor, s.stateEventCheckFor(actor))
	if err != nil || len(refs) != 1 || refs[0].DeliveryReport == "" {
		t.Fatal(refs, err)
	}
	noticed, err := s.wakeForNotice(ctx, actor, refs[0])
	if err != nil || noticed == "" {
		t.Fatal("notice", noticed, err)
	}
	restarted, err := openMessageStore(filepath.Dir(s.dir), s.now)
	if err != nil {
		t.Fatal(err)
	}
	*now = now.Add(time.Hour)
	for range 4 {
		if err := restarted.sweepExpiry(ctx); err != nil {
			t.Fatal(err)
		}
	}
	after, err := restarted.messageEventCandidates(ctx, actor, restarted.stateEventCheckFor(actor))
	if err != nil || len(after) != 1 || after[0] != refs[0] {
		t.Fatal("restart changed the sender's reports", after, err)
	}
	if again, err := restarted.wakeForNotice(ctx, actor, after[0]); err != nil || again != noticed {
		t.Fatal("restart wrote a new notice", noticed, again, err)
	}
	page, _ := restarted.deliveryPage(ctx, actor.Account, actor.Program, actor.Context, "sender", "", true, map[string]string{after[0].Key: after[0].Token}, after)
	if page.Outcome != msg.OutcomePage || len(page.Messages) != 1 {
		t.Fatal(page)
	}
	body := page.Messages[0].Body
	if !strings.Contains(body, out.MessageID) || !strings.Contains(body, "not delivered") || !strings.Contains(body, "expired") {
		t.Fatalf("report body %q names neither its message nor its outcome", body)
	}
}

// A report held back by the sender's full event log waits for the event that
// frees a slot: the expiry timer stays quiet while the log is full, and the
// sender's acknowledgment of an older report publishes it at once.
func TestMessagesNoLossFullLogReportFollowsAckWithoutRestart(t *testing.T) {
	s, now, actor, request := messagesStoreFixture(t)
	ctx := context.Background()
	out := s.accept(ctx, actor, "native-claude", request, false, "")
	if out.Outcome != msg.OutcomeSent {
		t.Fatal(out)
	}
	refs := seedMessagesFullDeliveryLog(t, s, actor, false)
	*now = now.Add(2 * time.Hour)
	if err := s.sweepExpiry(ctx); err != nil {
		t.Fatal(err)
	}
	if at, due := s.nextExpiry(); due {
		t.Fatalf("expiry polls a full event log at %v", at.Sub(*now))
	}
	if err := s.observeDeliveryReport(ctx, actor, refs[0]); err != nil {
		t.Fatal(err)
	}
	if at, due := s.nextExpiry(); !due || at.After(*now) {
		t.Fatal("the freed slot did not wake expiry", at, due)
	}
	if err := s.sweepExpiry(ctx); err != nil {
		t.Fatal(err)
	}
	record, err := s.readRecord(ctx, s.key(actor, request.IdempotencyKey))
	if err != nil || record.Delivery == nil || !record.Delivery.Reported {
		t.Fatalf("pending report stayed unpublished after a slot freed: %+v %v", record, err)
	}
	found := false
	for _, h := range messagesNoLossReports(t, s, actor) {
		found = found || h.MessageID == out.MessageID
	}
	if !found {
		t.Fatal("sender inbox lacks the report")
	}
	if at, due := s.nextExpiry(); due {
		t.Fatal("settled expiry stays scheduled", at)
	}
}

// A receiving chat retired outside a launcher box ends every message waiting
// for it as undelivered, context_closed, and its sender hears so once. A
// later send to the retired chat says so at once.
func TestMessagesNoLossRetiredChatEndsWaitingMessagesContextClosed(t *testing.T) {
	s, now, actor, request := messagesStoreFixture(t)
	ctx := t.Context()
	bound := *now
	chat := &msg.ChatBinding{ChatID: "before-keep", ChatTitle: "Older chat"}
	original, err := s.contextForChat(ctx, actor.Account, actor.Program, chat.ChatID, chat)
	if err != nil {
		t.Fatal(err)
	}
	sender := actor
	sender.Program, sender.Application, sender.Context = "native-claude", "claude", "asker"
	request.To, request.Context, request.ExpiresUnixMs = "app:codex", original, now.Add(6*time.Hour).UnixMilli()
	sent := s.accept(ctx, sender, actor.Program, request, false, "")
	if sent.Outcome != msg.OutcomeSent {
		t.Fatal(sent)
	}
	keep := messageChatAdmission{Identity: strings.Repeat("ab", 24), KeptMs: bound.Add(time.Hour).UnixMilli()}
	*now = bound.Add(2 * time.Hour)
	updated, err := openMessageStore(filepath.Dir(s.dir), s.now)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := updated.contextForAdmittedChat(ctx, actor.Account, actor.Program, chat.ChatID, keep, chat); err != nil || got == original {
		t.Fatal("the older chat was not retired behind its replacement", got, err)
	}
	record, _, err := updated.readByID(ctx, sent.MessageID)
	if err != nil || record == nil || record.Delivery == nil || record.Delivery.State != msg.DeliveryUndelivered || record.Delivery.Reason != msg.UndeliveredReasonContextClosed {
		t.Fatalf("waiting message did not end context_closed: %+v %v", record, err)
	}
	if refs, err := updated.queueCandidates(ctx, actor.Account, actor.Program, original); err != nil || len(refs) != 0 {
		t.Fatal("retired chat kept its queue", refs, err)
	}
	// A repeated claim and the later expiry add no second report.
	if _, err := updated.contextForAdmittedChat(ctx, actor.Account, actor.Program, chat.ChatID, keep, chat); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(8 * time.Hour)
	for range 4 {
		if err := updated.sweepExpiry(ctx); err != nil {
			t.Fatal(err)
		}
	}
	reports := messagesNoLossReports(t, updated, sender)
	if len(reports) != 1 || reports[0].MessageID != sent.MessageID || reports[0].Undelivered == nil || *reports[0].Undelivered != msg.UndeliveredReasonContextClosed {
		t.Fatalf("sender reports %+v", reports)
	}
}

// messagesNoLossRetiredChat binds a chat before the Keep and returns the
// sender, the request addressed to it and the Keep that retires it.
func messagesNoLossRetiredChat(t *testing.T) (*messageStore, *time.Time, messageActor, messageActor, msg.SendRequest, *msg.ChatBinding, messageChatAdmission) {
	t.Helper()
	s, now, actor, request := messagesStoreFixture(t)
	chat := &msg.ChatBinding{ChatID: "before-keep", ChatTitle: "Older chat"}
	original, err := s.contextForChat(t.Context(), actor.Account, actor.Program, chat.ChatID, chat)
	if err != nil {
		t.Fatal(err)
	}
	sender := actor
	sender.Program, sender.Application, sender.Context = "native-claude", "claude", "asker"
	request.To, request.Context, request.ExpiresUnixMs = "app:codex", original, now.Add(6*time.Hour).UnixMilli()
	keep := messageChatAdmission{Identity: strings.Repeat("ab", 24), KeptMs: now.Add(time.Hour).UnixMilli()}
	*now = now.Add(2 * time.Hour)
	return s, now, actor, sender, request, chat, keep
}

// Retiring a chat tells a sender still awaiting permission only "refused".
func TestMessagesNoLossRetiredChatHeldMessageEndsRefused(t *testing.T) {
	s, _, actor, sender, request, chat, keep := messagesNoLossRetiredChat(t)
	ctx := t.Context()
	sent := s.accept(ctx, sender, actor.Program, request, true, "")
	if sent.Outcome != msg.OutcomeSent || !sent.AwaitingPermission {
		t.Fatal(sent)
	}
	if _, err := s.contextForAdmittedChat(ctx, actor.Account, actor.Program, chat.ChatID, keep, chat); err != nil {
		t.Fatal(err)
	}
	record, _, err := s.readByID(ctx, sent.MessageID)
	if err != nil || record == nil || record.Delivery == nil || record.Delivery.Reason != msg.UndeliveredReasonRefused {
		t.Fatalf("held message: %+v %v", record, err)
	}
	header, err := msg.DecodeHeader([]byte(record.Delivery.Report))
	if err != nil || header.Undelivered == nil || *header.Undelivered != msg.UndeliveredReasonRefused {
		t.Fatal("held sender's report", header, err)
	}
}

// A failed retirement pass leaves the claim unremembered, so the next
// identical claim retires the address.
func TestMessagesNoLossRetiredChatFailedPassRetriesOnNextClaim(t *testing.T) {
	s, _, actor, sender, request, chat, keep := messagesNoLossRetiredChat(t)
	ctx := t.Context()
	sent := s.accept(ctx, sender, actor.Program, request, false, "")
	if sent.Outcome != msg.OutcomeSent {
		t.Fatal(sent)
	}
	s.boundary = func(at string) error {
		if at == "delivery_before_terminal" {
			return errMessagesNoLossCrash
		}
		return nil
	}
	if _, err := s.contextForAdmittedChat(ctx, actor.Account, actor.Program, chat.ChatID, keep, chat); err != nil {
		t.Fatal(err)
	}
	if record, _, err := s.readByID(ctx, sent.MessageID); err != nil || record.Delivery != nil {
		t.Fatal("the failing pass ended the message", record, err)
	}
	s.boundary = nil
	if _, err := s.contextForAdmittedChat(ctx, actor.Account, actor.Program, chat.ChatID, keep, chat); err != nil {
		t.Fatal(err)
	}
	record, _, err := s.readByID(ctx, sent.MessageID)
	if err != nil || record.Delivery == nil || record.Delivery.Reason != msg.UndeliveredReasonContextClosed {
		t.Fatalf("the next claim did not retry: %+v %v", record, err)
	}
}

// A caller holding another lock binds first and retires after release:
// bindAdmittedChat leaves the waiting message until its finish runs.
func TestMessagesNoLossRetiredChatBindLeavesRetireToFinish(t *testing.T) {
	s, _, actor, sender, request, chat, keep := messagesNoLossRetiredChat(t)
	ctx := t.Context()
	sent := s.accept(ctx, sender, actor.Program, request, false, "")
	if sent.Outcome != msg.OutcomeSent {
		t.Fatal(sent)
	}
	_, finish, err := s.bindAdmittedChat(ctx, actor.Account, actor.Program, chat.ChatID, keep, chat)
	if err != nil {
		t.Fatal(err)
	}
	if record, _, err := s.readByID(ctx, sent.MessageID); err != nil || record.Delivery != nil {
		t.Fatal("binding retired before its finish", record, err)
	}
	finish()
	record, _, err := s.readByID(ctx, sent.MessageID)
	if err != nil || record.Delivery == nil || record.Delivery.Reason != msg.UndeliveredReasonContextClosed {
		t.Fatalf("finish did not retire: %+v %v", record, err)
	}
}

// A parked expiry item resumes when its report reaches the sender's log by a
// path that drops no entry, as the progress worker's publication.
func TestMessagesNoLossParkedExpiryResumesOnProgressPublication(t *testing.T) {
	s, now, actor, request := messagesStoreFixture(t)
	ctx := context.Background()
	out := s.accept(ctx, actor, "native-claude", request, false, "")
	if out.Outcome != msg.OutcomeSent {
		t.Fatal(out)
	}
	seedMessagesFullDeliveryLog(t, s, actor, false)
	*now = now.Add(2 * time.Hour)
	if err := s.sweepExpiry(ctx); err != nil {
		t.Fatal(err)
	}
	if _, due := s.nextExpiry(); due {
		t.Fatal("expiry did not park behind the full log")
	}
	messagesNoLossFreeSlot(t, s, actor)
	key := s.key(actor, request.IdempotencyKey)
	record, err := s.readRecord(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	// The progress worker's step for a record with a pending report.
	if err := s.finishDelivery(ctx, key, record.Token, record.Delivery.State, record.Delivery.Reason); err != nil {
		t.Fatal(err)
	}
	if at, due := s.nextExpiry(); !due || at.After(*now) {
		t.Fatal("publication did not resume the parked expiry", at, due)
	}
	if err := s.sweepExpiry(ctx); err != nil {
		t.Fatal(err)
	}
	if at, due := s.nextExpiry(); due {
		t.Fatal("expiry stayed scheduled after its report published", at)
	}
}

// messagesNoLossFreeSlot drops the oldest entry of the actor's first event
// page as another writer would, without this store's page change.
func messagesNoLossFreeSlot(t *testing.T, s *messageStore, actor messageActor) {
	t.Helper()
	page := filepath.Join(s.eventPath(actor), fmt.Sprintf("%048x.json", 1))
	raw, err := os.ReadFile(page)
	if err != nil {
		t.Fatal(err)
	}
	var p messageEventPage
	if err := json.Unmarshal(raw, &p); err != nil {
		t.Fatal(err)
	}
	p.Entries = p.Entries[1:]
	if raw, err = json.Marshal(p); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(page, raw, 0600); err != nil {
		t.Fatal(err)
	}
}

// The progress worker can take a report between expiry's failed reservation
// and its block: the attempt then stays due and does not park behind the
// stale block, which no later dropped entry may ever clear.
func TestMessagesNoLossExpiryUnblockedMidAttemptStaysDue(t *testing.T) {
	s, now, actor, request := messagesStoreFixture(t)
	ctx := context.Background()
	out := s.accept(ctx, actor, "native-claude", request, false, "")
	if out.Outcome != msg.OutcomeSent {
		t.Fatal(out)
	}
	seedMessagesFullDeliveryLog(t, s, actor, false)
	key := s.key(actor, request.IdempotencyKey)
	record, err := s.readRecord(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	id := messageExpiryIdentity{key, record.Token}
	*now = now.Add(2 * time.Hour)
	stepped := false
	s.boundary = func(at string) error {
		if at == "event_log_full" && !stepped {
			stepped = true
			// What a freed slot and the progress worker's
			// markDeliveryReported do in this window.
			messagesNoLossFreeSlot(t, s, actor)
			s.progress.unblockRecord(id)
			s.expiry.resumeRecord(id, *now)
		}
		return nil
	}
	if err := s.sweepExpiry(ctx); err != nil {
		t.Fatal(err)
	}
	if !stepped {
		t.Fatal("the reservation never met a full log")
	}
	// The same sweep retries the attempt at once and publishes the report.
	if record, err = s.readRecord(ctx, key); err != nil || record.Delivery == nil || !record.Delivery.Reported {
		t.Fatalf("expiry parked behind a block cleared during its attempt: %+v %v", record, err)
	}
	if at, due := s.nextExpiry(); due {
		t.Fatal("settled expiry stays scheduled", at)
	}
}
