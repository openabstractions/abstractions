package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	awire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	cas "github.com/openabstractions/abstraction-cas/go"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
)

type recoveringNoticeSink struct {
	messageAuditSink
	fail bool
}

func (s *recoveringNoticeSink) Write(record logstore.Record) error {
	if s.fail {
		return errors.New("SECRET_SINK_ERROR")
	}
	return s.messageAuditSink.Write(record)
}

func TestWaitingNotificationPersistsDiagnosticAcrossSinkOutage(t *testing.T) {
	ctx := t.Context()
	h, _, actor, q := runtimeNamedNoticeFixture(t)
	book := h.messageNotices.book
	h.messageNotices.book = nil
	sink := &recoveringNoticeSink{fail: true}
	h.messageNotices.logs = sink
	if got := h.messages.accept(ctx, actor, "native-target", q, false, ""); got.Outcome != msg.OutcomeSent {
		t.Fatal(got)
	}
	key := h.messages.key(actor, q.IdempotencyKey)
	read := func() *messageRecord {
		t.Helper()
		record, err := h.messages.readRecord(ctx, key)
		if err != nil || record == nil {
			t.Fatal(record, err)
		}
		return record
	}
	if err := h.progressMessageNotifications(ctx, key, read()); err == nil || strings.Contains(err.Error(), "SECRET_") {
		t.Fatal("expected a closed diagnostic during the sink outage")
	}
	if record := read(); !waitingNoticeFailurePending(record) || record.WaitingNotice.Settled {
		t.Fatal("the unavailable sink consumed a pending diagnostic")
	}
	h.messageNotices.book = book
	if err := h.progressMessageNotifications(ctx, key, read()); err == nil {
		t.Fatal("expected diagnostic still pending while the sink is down")
	}
	if record := read(); !waitingNoticeFailurePending(record) || !record.WaitingNotice.Settled {
		t.Fatal("the independent sink failure prevented the Book from settling")
	}
	sink.fail = false
	if err := h.progressMessageNotifications(ctx, key, read()); err != nil {
		t.Fatal(err)
	}
	if waitingNoticeFailurePending(read()) || len(sink.records) != 1 || sink.records[0].Attrs["outcome"] != "unavailable" ||
		sink.records[0].Attrs["event_id"] == "" {
		t.Fatal("the confirmed Post and recovered sink should leave one original diagnostic", sink.records)
	}
}

func TestWaitingNotificationDismissedBeforePostReadbackIsSettled(t *testing.T) {
	ctx := t.Context()
	h, _, actor, q := runtimeNamedNoticeFixture(t)
	sink := &messageAuditSink{}
	h.messageNotices.logs = sink
	if got := h.messages.accept(ctx, actor, "native-target", q, false, ""); got.Outcome != msg.OutcomeSent {
		t.Fatal(got)
	}
	key := h.messages.key(actor, q.IdempotencyKey)
	record, err := h.messages.readRecord(ctx, key)
	if err != nil || record == nil {
		t.Fatal(record, err)
	}
	h.messages.boundary = func(at string) error {
		if at == "notification_posted" {
			return errors.New("fixture lost Post readback")
		}
		return nil
	}
	if err := h.progressMessageNotifications(ctx, key, record); err == nil {
		t.Fatal("expected replay boundary after Book Post")
	}
	h.messages.boundary = nil
	book := h.messageNotices.book
	rows, _, err := book.NotificationHistory()
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	closed, err := book.DecideNotification(rows[0].ID, asks.NotificationDismiss, "", h.messageNotices.rights.self().Program, func(string) error { return nil })
	if err != nil || closed.Outcome != awire.NotificationDecisionOutcomeDismissed {
		t.Fatal(closed, err)
	}
	if err := h.progressMessageNotifications(ctx, key, record); err != nil {
		t.Fatal(err)
	}
	final, err := h.messages.readRecord(ctx, key)
	if err != nil || final == nil || final.WaitingNotice == nil || !final.WaitingNotice.Settled || !final.WaitingNotice.Closed ||
		final.WaitingNotice.NotificationID != rows[0].ID || len(sink.records) != 0 {
		t.Fatal("a replay of the completed Book Post must not reopen or warn", final, err, sink.records)
	}
}

func TestWaitingNotificationDiagnosticSurvivesCanonicalExpiry(t *testing.T) {
	ctx := t.Context()
	h, now, actor, request := runtimeNamedNoticeFixture(t)
	sink := &recoveringNoticeSink{fail: true}
	h.messageNotices.logs = sink
	h.messageNotices.book = nil
	request.Body = "SECRET_EXPIRED_BODY"
	got := h.messages.accept(ctx, actor, "native-target", request, false, "")
	if got.Outcome != msg.OutcomeSent {
		t.Fatal(got)
	}
	key := h.messages.key(actor, request.IdempotencyKey)
	read := func() *messageRecord {
		t.Helper()
		record, err := h.messages.readRecord(ctx, key)
		if err != nil || record == nil {
			t.Fatal(err)
		}
		return record
	}
	if err := h.progressMessageNotifications(ctx, key, read()); err == nil || !waitingNoticeFailurePending(read()) {
		t.Fatal("the failure was not retained while logging was unavailable")
	}
	*now = time.UnixMilli(request.ExpiresUnixMs + 1)
	if err := h.messages.sweepExpiry(ctx); err != nil {
		t.Fatal(err)
	}
	expired := read()
	if expired.Profile != "messages-expired@1" || len(expired.Spec) != 0 || expired.WaitingNotice != nil || !waitingNoticeFailurePending(expired) {
		t.Fatal("expiry must drop the notice and payload, keeping only the pending diagnostic")
	}
	raw, err := os.ReadFile(h.messages.recordPath(key))
	if err != nil || strings.Contains(string(raw), "SECRET_EXPIRED_BODY") {
		t.Fatal("expired message content remains")
	}
	request.AnswerByUnixMs = now.Add(time.Minute).UnixMilli()
	request.ExpiresUnixMs = now.Add(time.Hour).UnixMilli()
	if got := h.messages.accept(ctx, actor, "native-target", request, false, ""); got.Outcome != msg.OutcomeUnknown {
		t.Fatal("key reuse discarded the pending receipt", got)
	}
	sink.fail = false
	if err := h.progressMessages(ctx); err != nil {
		t.Fatal(err)
	}
	if waitingNoticeFailurePending(read()) || len(sink.records) != 1 || sink.records[0].Attrs["outcome"] != "unavailable" {
		t.Fatal("the existing progress roster lost the expired diagnostic", sink.records)
	}
	if err := h.messages.sweepExpiry(ctx); err != nil {
		t.Fatal(err)
	}
	if got := h.messages.accept(ctx, actor, "native-target", request, false, ""); got.Outcome != msg.OutcomeSent {
		t.Fatal("acknowledged diagnostic did not release expired-key reuse", got)
	}
}

func TestWaitingNotificationBookIOFailureCrossesExpiry(t *testing.T) {
	for _, swept := range []bool{false, true} {
		name := "expired live profile"
		if swept {
			name = "swept before Book returns"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			h, now, actor, request := runtimeNamedNoticeFixture(t)
			s := h.messages
			sink := &recoveringNoticeSink{fail: true}
			h.messageNotices.logs = sink
			path := filepath.Join(t.TempDir(), "application.json")
			book, err := asks.LoadApplicationBook(path)
			if err != nil {
				t.Fatal(err)
			}
			h.messageNotices.book = book
			request.Subject, request.Body = "SECRET_SUBJECT", "SECRET_BODY"
			if got := s.accept(ctx, actor, "native-target", request, false, ""); got.Outcome != msg.OutcomeSent {
				t.Fatal(got)
			}
			key := s.key(actor, request.IdempotencyKey)
			read := func() *messageRecord {
				t.Helper()
				current, err := s.readRecord(ctx, key)
				if err != nil || current == nil {
					t.Fatal(current, err)
				}
				return current
			}
			original := read()
			var reused msg.SendResult
			s.boundary = func(at string) error {
				if at != "notification_post_authorized" {
					return nil
				}
				// The real Book already read its original bytes and authorized
				// the request while live. Its final comparison must fail.
				*now = time.UnixMilli(request.ExpiresUnixMs + 1)
				if swept {
					if err := s.sweepExpiry(ctx); err != nil {
						t.Fatal(err)
					}
					if expired := read(); expired.Profile != "messages-expired@1" || len(expired.Spec) != 0 || expired.WaitingNotice != nil {
						t.Fatal("expiry retained private message data")
					}
				}
				request.AnswerByUnixMs, request.ExpiresUnixMs = now.Add(time.Minute).UnixMilli(), now.Add(time.Hour).UnixMilli()
				reused = s.accept(ctx, actor, "native-target", request, false, "")
				return os.WriteFile(path, []byte("SECRET_BOOK_REPLACEMENT"), 0600)
			}
			if err := h.progressMessageNotifications(ctx, key, original); !errors.Is(err, cas.ErrMoved) || strings.Contains(err.Error(), "SECRET_") {
				t.Fatal("expected a genuine safe Book comparison error", err)
			}
			s.boundary = nil
			if current := read(); reused.Outcome != msg.OutcomeUnknown || current.Token != original.Token || !waitingNoticeFailurePending(current) {
				t.Fatalf("in-flight expiry lost the first Post failure: reuse=%s, original=%t, pending=%t",
					reused.Outcome, current.Token == original.Token, waitingNoticeFailurePending(current))
			}
			if err := s.sweepExpiry(ctx); err != nil {
				t.Fatal(err)
			}
			if raw, err := os.ReadFile(s.recordPath(key)); err != nil || strings.Contains(string(raw), "SECRET_") {
				t.Fatal("the pending receipt retained expired content", err)
			}
			sink.fail = false
			for range 2 {
				if err := h.progressMessages(ctx); err != nil {
					t.Fatal(err)
				}
			}
			if len(sink.records) != 1 || sink.records[0].Attrs["event_id"] != messageDigest("waiting-notification-failure\x00"+original.Token) ||
				sink.records[0].Attrs["outcome"] != "post_error" || waitingNoticeFailurePending(read()) {
				t.Fatal("expired Post failed to leave one original warning", sink.records)
			}
			if got := s.accept(ctx, actor, "native-target", request, false, ""); got.Outcome != msg.OutcomeSent {
				t.Fatal("resolved Post blocked key reuse", got)
			}
			if current := read(); current.Token == original.Token || current.WaitingNoticePostFailure != nil {
				t.Fatal("the replacement inherited the original Post failure")
			}
		})
	}
}

func TestWaitingNotificationDiagnosticFencesStaleExpiredKeyPublication(t *testing.T) {
	ctx := t.Context()
	h, now, actor, request := runtimeNamedNoticeFixture(t)
	h.messageNotices.logs = &recoveringNoticeSink{fail: true}
	h.messageNotices.book = nil
	s := h.messages
	const receiver = "native-target"
	if got := s.accept(ctx, actor, receiver, request, false, ""); got.Outcome != msg.OutcomeSent {
		t.Fatal(got)
	}
	key := s.key(actor, request.IdempotencyKey)
	old, err := s.readRecord(ctx, key)
	if err != nil || old == nil || waitingNoticeFailurePending(old) {
		t.Fatal(old, err)
	}
	// Pause replacement after reading the old acceptance. The post owner
	// records an unlogged failure while that acceptance is still live.
	if err := h.progressMessageNotifications(ctx, key, old); err == nil {
		t.Fatal("the Book and warning sink should both be unavailable")
	}
	*now = time.UnixMilli(request.ExpiresUnixMs + 1)
	request.AnswerByUnixMs = now.Add(time.Minute).UnixMilli()
	request.ExpiresUnixMs = now.Add(time.Hour).UnixMilli()
	s.mu.Lock()
	result := s.acceptRecord(ctx, actor, receiver, request, false, "", nil, key, old)
	s.mu.Unlock()
	current, err := s.readRecord(ctx, key)
	if err != nil || current == nil || current.Token != old.Token || !waitingNoticeFailurePending(current) || result.Outcome != msg.OutcomeUnknown {
		t.Fatalf("the final key CAS lost a pending diagnostic: outcome %s, pending %t, err %v", result.Outcome, waitingNoticeFailurePending(current), err)
	}
}

func TestWaitingNotificationPostFailureReportsOnce(t *testing.T) {
	for _, tc := range []struct{ failure, outcome string }{
		{"missing book", "unavailable"},
		{"refused request", "invalid"},
		{"book read error", "post_error"},
	} {
		t.Run(tc.failure, func(t *testing.T) {
			ctx := context.Background()
			h, _, actor, request := runtimeNamedNoticeFixture(t)
			sink := &messageAuditSink{}
			h.messageNotices.logs = sink
			book, scope := h.messageNotices.book, h.messageNotices.scope
			switch tc.failure {
			case "missing book":
				h.messageNotices.book = nil
			case "refused request":
				h.messageNotices.scope = ""
			case "book read error":
				path := filepath.Join(t.TempDir(), "SECRET_POST_PATH.json")
				var err error
				h.messageNotices.book, err = asks.LoadApplicationBook(path)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte("SECRET_BOOK_ERROR"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			request.Subject, request.Body = "SECRET_NOTICE_SUBJECT", "SECRET_NOTICE_BODY"
			if result := h.messages.accept(ctx, actor, "native-target", request, false, ""); result.Outcome != msg.OutcomeSent {
				t.Fatal(result)
			}
			key := h.messages.key(actor, request.IdempotencyKey)
			r, err := h.messages.readRecord(ctx, key)
			if err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if err := h.progressMessageNotifications(ctx, key, r); err == nil {
					t.Fatal("the failed post should remain pending")
				}
			}
			pending, err := h.messages.readRecord(ctx, key)
			if err != nil || pending.WaitingNotice == nil || pending.WaitingNotice.Settled {
				t.Fatalf("post changed the existing disposition: %+v %v", pending, err)
			}
			if len(sink.records) != 1 || sink.records[0].Level != logstore.LevelWarn || sink.records[0].Attrs["outcome"] != tc.outcome {
				t.Fatalf("want one WARN for %s, got %+v", tc.outcome, sink.records)
			}
			raw, err := json.Marshal(sink.records)
			if err != nil || strings.Contains(string(raw), "SECRET_") {
				t.Fatal("the notification or error leaked to the diagnostic")
			}
			h.messageNotices.book, h.messageNotices.scope = book, scope
			if err := h.progressMessageNotifications(ctx, key, r); err != nil {
				t.Fatal(err)
			}
			posted, err := h.messages.readRecord(ctx, key)
			if err != nil || !posted.WaitingNotice.Settled || posted.WaitingNotice.NotificationID == "" || len(sink.records) != 1 {
				t.Fatalf("retry did not settle the original notice: %+v %v", posted, err)
			}
		})
	}
}

// runtimeNamedNoticeFixture writes new waiting notices in the runtime-named
// form, whose post failures this file covers.
func runtimeNamedNoticeFixture(t *testing.T) (*applicationsHost, *time.Time, messageActor, msg.SendRequest) {
	t.Helper()
	saved := newWaitingNoticeProfile
	newWaitingNoticeProfile = ""
	t.Cleanup(func() { newWaitingNoticeProfile = saved })
	return messagesNoticeFixture(t)
}
