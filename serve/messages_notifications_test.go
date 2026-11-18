package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	awire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

func messagesNoticeFixture(t *testing.T) (*applicationsHost, *time.Time, messageActor, msg.SendRequest) {
	t.Helper()
	s, now, actor, request := messagesStoreFixture(t)
	*now = time.Now()
	request.Kind = msg.KindQuestion
	request.ExpiresUnixMs = now.Add(time.Hour).UnixMilli()
	request.AnswerByUnixMs = now.Add(30 * time.Minute).UnixMilli()
	a, book := firstUseBook(t)
	a.rights = testRights(t, t.TempDir())
	if err := a.rights.policy.RegisterAction(notificationPostAction); err != nil {
		t.Fatal(err)
	}
	if err := a.rights.policy.Set(a.rights.self(), notificationPostAction, notificationPostResource, true); err != nil {
		t.Fatal(err)
	}
	a.book = book
	actor.Program = noticeSender(t, a, "native-codex")
	d := &applicationDirectory{instances: map[string]applicationLease{}, now: s.now}
	h := &applicationsHost{messages: s, messageNotices: a, directory: d}
	return h, now, actor, request
}

// noticeSender is an absolute sender program holding the notification right.
func noticeSender(t *testing.T, a *runtimeAsks, name string) string {
	t.Helper()
	program := filepath.Join(t.TempDir(), name+".exe")
	if err := a.rights.policy.Set(rights.Subject{Account: "account", Program: program}, notificationPostAction, notificationPostResource, true); err != nil {
		t.Fatal(err)
	}
	return program
}

func TestMessagesNotificationsWaitingCoalescesReceiverHourAndReplays(t *testing.T) {
	ctx := context.Background()
	h, _, actor, request := messagesNoticeFixture(t)
	for i := 0; i < 3; i++ {
		a := actor
		a.Application = fmt.Sprintf("source-%d", i)
		a.Program = noticeSender(t, h.messageNotices, fmt.Sprintf("native-source-%d", i))
		q := request
		q.IdempotencyKey = fmt.Sprintf("key-%d", i)
		q.Body = fmt.Sprintf("private body-%d", i)
		q.AnswerByUnixMs += int64(i)
		result := h.messages.accept(ctx, a, "native-target", q, false, "")
		if result.Outcome != msg.OutcomeSent {
			t.Fatal(result)
		}
		key := h.messages.key(a, q.IdempotencyKey)
		r, _ := h.messages.readRecord(ctx, key)
		if err := h.progressMessageNotifications(ctx, key, r); err != nil {
			t.Fatal(err)
		}
		if err := h.progressMessageNotifications(ctx, key, r); err != nil {
			t.Fatal(err)
		}
	}
	rows, _, err := h.messageNotices.book.NotificationHistory()
	if err != nil || len(rows) != 3 || len(rows[0].Request.Actions) != 0 {
		t.Fatal(rows, err)
	}
	if rows[0].Request.Title != "Waiting for an answer" {
		t.Fatal(rows)
	}
}

func TestMessagesNotificationsNotesRunningTerminalAndBlock(t *testing.T) {
	for _, mode := range []string{"note", "running", "terminal", "block"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			h, now, actor, q := messagesNoticeFixture(t)
			receiver := filepath.Join(t.TempDir(), "native-target.exe")
			if err := os.WriteFile(receiver, []byte("inert identity fixture"), 0600); err != nil {
				t.Fatal(err)
			}
			if mode == "note" {
				q.Kind = msg.KindNote
				q.AnswerByUnixMs = 0
			}
			if mode == "running" {
				h.directory.instances["native"] = applicationLease{owner: rights.Subject{Program: receiver}, deadline: now.Add(time.Minute)}
			}
			if mode == "block" {
				if err := h.messageNotices.rights.policy.Set(rights.Subject{Account: actor.Account, Program: actor.Program}, notificationPostAction, notificationPostResource, false); err != nil {
					t.Fatal(err)
				}
			}
			result := h.messages.accept(ctx, actor, receiver, q, false, "")
			if result.Outcome != msg.OutcomeSent {
				t.Fatal(result)
			}
			key := h.messages.key(actor, q.IdempotencyKey)
			r, _ := h.messages.readRecord(ctx, key)
			if mode == "terminal" {
				if err := h.messages.transitionState(ctx, key, r, "cancel"); err != nil {
					t.Fatal(err)
				}
			}
			if err := h.progressMessageNotifications(ctx, key, r); err != nil {
				t.Fatal(err)
			}
			rows, _, err := h.messageNotices.book.NotificationHistory()
			if err != nil || len(rows) != 0 {
				t.Fatal(rows, err)
			}
		})
	}
}

func TestMessagesAuditCanonicalTaskOutcomeUpdates(t *testing.T) {
	ctx := context.Background()
	s, _, actor, q := messagesStoreFixture(t)
	q.Kind = msg.KindQuestion
	q.AnswerByUnixMs = q.ExpiresUnixMs
	h := &applicationsHost{messages: s}
	sink := &messageAuditSink{}
	if err := h.configureMessageAudit(sink); err != nil {
		t.Fatal(err)
	}
	defer h.messageAudit.close()
	got := s.accept(ctx, actor, "native-target", q, true, "")
	if got.Outcome != msg.OutcomeSent {
		t.Fatal(got)
	}
	key := s.key(actor, q.IdempotencyKey)
	r, _ := s.readRecord(ctx, key)
	for _, op := range []string{"", "release", "complete"} {
		if op != "" {
			if err := s.transitionState(ctx, key, r, op); err != nil {
				t.Fatal(err)
			}
		}
		if err := h.flushMessageAudit(ctx, key, r.Token); err != nil {
			t.Fatal(err)
		}
		if err := h.flushMessageAudit(ctx, key, r.Token); err != nil {
			t.Fatal(err)
		}
	}
	if len(sink.records) != 3 {
		t.Fatal(len(sink.records))
	}
	for i, want := range []string{"awaiting_permission", "submitted", "completed"} {
		a := sink.records[i].Attrs
		if a["outcome"] != want || a["message_id"] != got.MessageID || a["content_hmac"] != sink.records[0].Attrs["content_hmac"] {
			t.Fatal(a)
		}
	}
}

func TestMessagesNotificationsLostPostReplyUsesImmutableRequest(t *testing.T) {
	ctx := context.Background()
	h, _, actor, q := messagesNoticeFixture(t)
	got := h.messages.accept(ctx, actor, "native-target", q, false, "")
	if got.Outcome != msg.OutcomeSent {
		t.Fatal(got)
	}
	key := h.messages.key(actor, q.IdempotencyKey)
	r, _ := h.messages.readRecord(ctx, key)
	h.messages.boundary = func(at string) error {
		if at == "notification_posted" {
			return errors.New("inert lost reply")
		}
		return nil
	}
	if err := h.progressMessageNotifications(ctx, key, r); err == nil {
		t.Fatal("missing lost reply")
	}
	h.messages.boundary = nil
	if err := h.progressMessageNotifications(ctx, key, r); err != nil {
		t.Fatal(err)
	}
	rows, _, err := h.messageNotices.book.NotificationHistory()
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	current, err := h.messages.readRecord(ctx, key)
	if err != nil || !current.WaitingNotice.Settled || current.WaitingNotice.NotificationID != rows[0].ID {
		t.Fatal(current, err)
	}
}

func TestMessagesNotificationsRollingBoundaryAndConcurrentReservation(t *testing.T) {
	s, now, _, _ := messagesStoreFixture(t)
	*now = time.Date(2026, 10, 27, 12, 59, 59, 0, time.UTC)
	ctx := context.Background()
	notice := messageNotice{ReceiverProgram: "native-target", Request: awire.NotificationRequest{RequestRef: awire.RequestRef{Key: "notice", ReplayUntilMs: now.Add(2 * time.Hour).UnixMilli()}, Title: "Waiting for an answer", Body: "fixture", Delivery: awire.NotificationDeliveryNow, ExpiresMs: now.Add(time.Hour).UnixMilli(), Actions: []awire.NotificationAction{}}}
	key, token := messageDigest("first"), strings.Repeat("1", 48)
	_, owned, err := s.reserveReceiverNotice(ctx, "local-account", "native-target", key, token, notice)
	if err != nil || !owned {
		t.Fatal(owned, err)
	}
	*now = now.Add(2 * time.Second)
	if _, owned, err = s.reserveReceiverNotice(ctx, "local-account", "native-target", messageDigest("second"), token, notice); err != nil || owned {
		t.Fatal("UTC rollover reset rolling budget", owned, err)
	}
	replay, owned, err := s.reserveReceiverNotice(ctx, "local-account", "native-target", key, token, notice)
	if err != nil || !owned || replay.Request.RequestRef != notice.Request.RequestRef {
		t.Fatal(replay, owned, err)
	}
	*now = now.Add(time.Hour)
	var wg sync.WaitGroup
	winners := make(chan bool, 12)
	failures := make(chan error, 12)
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, ok, err := s.reserveReceiverNotice(ctx, "local-account", "native-target", messageDigest(fmt.Sprint(i)), token, notice)
			winners <- ok
			failures <- err
		}(i)
	}
	wg.Wait()
	close(winners)
	close(failures)
	count := 0
	for winner := range winners {
		if winner {
			count++
		}
	}
	for err := range failures {
		if err != nil {
			t.Fatal(err)
		}
	}
	if count != 1 {
		t.Fatal("concurrent receiver budget", count)
	}
}

func TestMessagesAuditTerminalOutcomeSurvivesLogGapAndExpiry(t *testing.T) {
	for _, operation := range []string{"complete", "cancel", "fail", "refuse"} {
		t.Run(operation, func(t *testing.T) {
			ctx := context.Background()
			s, now, actor, q := messagesStoreFixture(t)
			q.Kind = msg.KindQuestion
			q.AnswerByUnixMs = q.ExpiresUnixMs
			h := &applicationsHost{messages: s}
			sink := &messageAuditSink{}
			if err := h.configureMessageAudit(sink); err != nil {
				t.Fatal(err)
			}
			defer h.messageAudit.close()
			got := s.accept(ctx, actor, "native-target", q, false, "")
			if got.Outcome != msg.OutcomeSent {
				t.Fatal(got)
			}
			key := s.key(actor, q.IdempotencyKey)
			r, _ := s.readRecord(ctx, key)
			if err := h.flushMessageAudit(ctx, key, r.Token); err != nil {
				t.Fatal(err)
			}
			*now = now.Add(4 * time.Minute)
			if err := s.transitionState(ctx, key, r, operation); err != nil {
				t.Fatal(err)
			}
			*now = now.Add(2 * time.Hour)
			if _, err := s.expiryProgress(ctx); err != nil {
				t.Fatal(err)
			}
			if err := h.flushMessageAudit(ctx, key, r.Token); err != nil {
				t.Fatal(err)
			}
			if len(sink.records) != 2 {
				t.Fatal(len(sink.records))
			}
			want := map[string]string{"complete": "completed", "cancel": "canceled", "fail": "failed", "refuse": "rejected"}[operation]
			last := sink.records[1].Attrs
			if last["outcome"] != want || last["state_version"] != "1" || last["message_id"] != got.MessageID {
				t.Fatal(last)
			}
		})
	}
}

func TestMessagesNotificationsMaximumCanonicalMetadataFitsExistingOwners(t *testing.T) {
	ctx := context.Background()
	h, _, actor, q := messagesNoticeFixture(t)
	actor.Program = strings.Repeat("s", 4096)
	actor.ObservedProgram = actor.Program
	receiver := strings.Repeat("r", 4096)
	q.Body = strings.Repeat("\x01", 8192)
	q.Subject = strings.Repeat("é", 80)
	sink := &messageAuditSink{}
	if err := h.configureMessageAudit(sink); err != nil {
		t.Fatal(err)
	}
	defer h.messageAudit.close()
	got := h.messages.accept(ctx, actor, receiver, q, false, "")
	if got.Outcome != msg.OutcomeSent {
		t.Fatal("existing canonical capacity", got)
	}
	key := h.messages.key(actor, q.IdempotencyKey)
	r, err := h.messages.readRecord(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if err = h.progressMessageNotifications(ctx, key, r); err != nil {
		t.Fatal("notice metadata enlarged required capacity", err)
	}
	if _, err = h.messages.readRecord(ctx, key); err != nil {
		t.Fatal(err)
	}
}

func TestMessagesNotificationsTerminalWithdrawsAndPrepostRechecks(t *testing.T) {
	for _, point := range []string{"posted", "reserved"} {
		t.Run(point, func(t *testing.T) {
			ctx := context.Background()
			h, _, actor, q := messagesNoticeFixture(t)
			got := h.messages.accept(ctx, actor, "native-target", q, false, "")
			if got.Outcome != msg.OutcomeSent {
				t.Fatal(got)
			}
			key := h.messages.key(actor, q.IdempotencyKey)
			r, _ := h.messages.readRecord(ctx, key)
			if point == "reserved" {
				h.messages.boundary = func(at string) error {
					if at == "notice_before_post" {
						return h.messages.transitionState(ctx, key, r, "cancel")
					}
					return nil
				}
			}
			if err := h.progressMessageNotifications(ctx, key, r); err != nil {
				t.Fatal(err)
			}
			if point == "posted" {
				if err := h.messages.transitionState(ctx, key, r, "complete"); err != nil {
					t.Fatal(err)
				}
				if err := h.progressMessageNotifications(ctx, key, r); err != nil {
					t.Fatal(err)
				}
			}
			rows, _, err := h.messageNotices.book.NotificationHistory()
			if err != nil {
				t.Fatal(err)
			}
			if point == "reserved" && len(rows) != 0 {
				t.Fatal("terminal question posted", rows)
			}
			if point == "posted" && (len(rows) != 1 || rows[0].State != awire.NotificationStateWithdrawn) {
				t.Fatal("answered notification stayed waiting", rows)
			}
		})
	}
}

func TestMessagesNotificationsCreationBoundaryExpiryAndKeyReuse(t *testing.T) {
	for _, mode := range []string{"expiry", "replacement"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			h, now, actor, q := messagesNoticeFixture(t)
			got := h.messages.accept(ctx, actor, "native-target", q, false, "")
			if got.Outcome != msg.OutcomeSent {
				t.Fatal(got)
			}
			key := h.messages.key(actor, q.IdempotencyKey)
			r, _ := h.messages.readRecord(ctx, key)
			h.messages.boundary = func(at string) error {
				if at != "before_notice_record" {
					return nil
				}
				h.messages.boundary = nil
				*now = now.Add(2 * time.Hour)
				if mode == "expiry" {
					return h.messages.expireRecord(ctx, messagePointer{Key: key, Token: r.Token, ID: r.ID, AcceptedAt: r.AcceptedAt, ExpiresUnixMs: r.ExpiresUnixMs})
				}
				q.Body = "replacement"
				q.ExpiresUnixMs = now.Add(time.Hour).UnixMilli()
				q.AnswerByUnixMs = q.ExpiresUnixMs
				if replacement := h.messages.accept(ctx, actor, "native-target", q, false, ""); replacement.Outcome != msg.OutcomeSent {
					return fmt.Errorf("replacement outcome %s", replacement.Outcome)
				}
				return nil
			}
			if err := h.progressMessageNotifications(ctx, key, r); err != nil {
				t.Fatal(err)
			}
			rows, _, err := h.messageNotices.book.NotificationHistory()
			if err != nil || len(rows) != 0 {
				t.Fatal("obsolete work posted", rows, err)
			}
			current, err := h.messages.readRecord(ctx, key)
			if err != nil || current == nil || current.WaitingNotice != nil {
				t.Fatal(current, err)
			}
			if mode == "replacement" && current.Token == r.Token {
				t.Fatal("key replacement fixture did not replace")
			}
		})
	}
}
