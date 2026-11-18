package main

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	cas "github.com/openabstractions/abstraction-cas/go"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
)

const waitingNoticePostWarning = "Waiting notification could not be posted"

var (
	errMessageNotificationsUnavailable = errors.New("messages: notifications unavailable")
	errMessageNotificationPending      = errors.New("messages: waiting notification pending")
)

type waitingNoticeFailure struct {
	Outcome  string
	At       int64
	Reported bool `json:",omitempty"`
}

func (f *waitingNoticeFailure) pending() bool { return f != nil && !f.Reported }

func waitingNoticeFailurePending(r *messageRecord) bool {
	return r != nil && r.WaitingNoticePostFailure.pending()
}

// The runtime's state-directory claim keeps this bounded ownership local to
// one process. Expiry may remove the content while Post runs. Its exact token
// and expiry roster entry stay until the outcome is known and safely retained.
type waitingNoticePost struct {
	token   string
	failure *waitingNoticeFailure
}

func (s *messageStore) beginWaitingNoticePost(key, token string) *waitingNoticePost {
	s.noticePostMu.Lock()
	defer s.noticePostMu.Unlock()
	if s.noticePosts[key] != nil || len(s.noticePosts) >= asks.MaxNotificationAdmissions {
		return nil
	}
	if s.noticePosts == nil {
		s.noticePosts = make(map[string]*waitingNoticePost)
	}
	post := &waitingNoticePost{token: token}
	s.noticePosts[key] = post
	return post
}

func (s *messageStore) readWaitingNoticePost(key, token string) (*waitingNoticePost, *waitingNoticeFailure) {
	s.noticePostMu.Lock()
	defer s.noticePostMu.Unlock()
	if post := s.noticePosts[key]; post != nil && post.token == token {
		return post, post.failure
	}
	return nil, nil
}

func (s *messageStore) waitingNoticePosting(key, token string) bool {
	post, _ := s.readWaitingNoticePost(key, token)
	return post != nil
}

func (s *messageStore) waitingNoticeNeedsReport(key string, record *messageRecord) bool {
	_, failure := s.readWaitingNoticePost(key, record.Token)
	return failure != nil || waitingNoticeFailurePending(record)
}

func (s *messageStore) finishWaitingNoticePost(key string, post *waitingNoticePost, failure *waitingNoticeFailure) {
	s.noticePostMu.Lock()
	if s.noticePosts[key] == post {
		if failure != nil {
			post.failure = failure
		} else {
			delete(s.noticePosts, key)
		}
	}
	s.noticePostMu.Unlock()
	if failure != nil {
		s.advance()
	}
}

// The original cause still tells the progress owner whether the operation
// failed. Its text belongs to the receiver and never goes into a diagnostic.
type waitingNoticePostError struct{ cause error }

func (e waitingNoticePostError) Error() string { return waitingNoticePostWarning }
func (e waitingNoticePostError) Unwrap() error { return e.cause }

// The generic cleanup reporter must not report Post again. A start may join
// its own error with a notice failure, so retain each independently owned cause.
func messageProgressReportable(err error) error {
	switch e := err.(type) {
	case waitingNoticePostError:
		return nil
	case interface{ Unwrap() []error }:
		remaining := make([]error, 0, len(e.Unwrap()))
		for _, cause := range e.Unwrap() {
			remaining = append(remaining, messageProgressReportable(cause))
		}
		return errors.Join(remaining...)
	default:
		return err
	}
}

func (s *messageStore) observeWaitingNoticeFailure(ctx context.Context, r *messageRecord, outcome string, cause error) *waitingNoticeFailure {
	if r.WaitingNoticePostFailure != nil || ctx.Err() != nil && errors.Is(cause, ctx.Err()) {
		return nil
	}
	if errors.Is(cause, errMessageNotificationsUnavailable) {
		outcome = "unavailable"
	}
	return &waitingNoticeFailure{At: s.now().UnixMilli(), Outcome: safeWaitingNoticeOutcome(outcome)}
}

// Replay the retained diagnostic after a log outage, even if the Book now
// posts successfully. The opaque ID deduplicates Activity when a successful
// append lost its acknowledgement. The sink has no keyed append operation.
func (h *applicationsHost) flushWaitingNoticePostFailure(ctx context.Context, key, token string) error {
	h.messageAuditMu.Lock()
	defer h.messageAuditMu.Unlock()
	if post, failure := h.messages.readWaitingNoticePost(key, token); failure != nil {
		finish, cancel := durableFinish(ctx)
		err := h.messages.retainWaitingNoticeFailure(finish, key, token, *failure)
		cancel()
		if err != nil {
			return err
		}
		h.messages.finishWaitingNoticePost(key, post, nil)
	}
	r, err := h.messages.readRecord(ctx, key)
	if err != nil || !waitingNoticeFailurePending(r) || r.Token != token {
		return err
	}
	failure := *r.WaitingNoticePostFailure
	eventID := messageDigest("waiting-notification-failure\x00" + token)
	record := logstore.Record{Schema: logstore.SchemaVersion, Time: logstore.At(time.UnixMilli(failure.At)),
		Level: logstore.LevelWarn, Msg: waitingNoticePostWarning, Attrs: map[string]string{
			"oa_event": "notification.waiting.post_failed", "outcome": safeWaitingNoticeOutcome(failure.Outcome), "event_id": eventID,
		}}
	var sink logstore.Sink
	if h.messageNotices != nil {
		sink = h.messageNotices.logs
	}
	if sink == nil && h.messageAudit != nil {
		sink = h.messageAudit.sink
	}
	if sink == nil || sink.Write(record) != nil {
		return errors.New("messages: notification Activity log unavailable")
	}
	if err := h.messages.at("waiting_notification_warned"); err != nil {
		return err
	}
	return h.messages.ackWaitingNoticeFailure(ctx, key, token, failure)
}

func safeWaitingNoticeOutcome(outcome string) string {
	switch outcome {
	case "unavailable", "invalid", "exhausted", "forbidden", "post_error":
		return outcome
	default:
		return "unknown"
	}
}

// The caller holds the original Post's exact key and token in noticePosts.
// The expired profile has already dropped the request and retains only this
// safe diagnostic. An existing first outcome wins every replay.
func (s *messageStore) retainWaitingNoticeFailure(ctx context.Context, key, token string, failure waitingNoticeFailure) error {
	return cas.ChangeLimitContext(ctx, s.recordPath(key), messageRecordLimit, func(raw []byte) ([]byte, error) {
		var head struct{ Profile, Token string }
		if err := json.Unmarshal(raw, &head); err != nil || head.Token != token {
			return nil, errors.New("messages: original notification acceptance unavailable")
		}
		switch head.Profile {
		case "messages-record@1":
			var current messageRecord
			if err := messageStoredJSON(raw, &current); err != nil || current.WaitingNotice == nil {
				return nil, errors.New("messages: invalid notification acceptance")
			}
			if current.WaitingNoticePostFailure == nil {
				current.WaitingNoticePostFailure = &failure
				return json.Marshal(current)
			}
		case "messages-expired@1":
			var expired messageExpiredRecord
			if err := messageStoredJSON(raw, &expired); err != nil {
				return nil, errors.New("messages: invalid expired notification acceptance")
			}
			if expired.WaitingNoticePostFailure == nil {
				expired.WaitingNoticePostFailure = &failure
				return json.Marshal(expired)
			}
		default:
			return nil, errors.New("messages: invalid notification acceptance profile")
		}
		return raw, nil
	})
}

// The append and this acknowledgment may straddle expiry. Only the expiry
// profile drops the receipt entirely, since the corresponding Post cannot run again.
func (s *messageStore) ackWaitingNoticeFailure(ctx context.Context, key, token string, failure waitingNoticeFailure) error {
	err := cas.ChangeLimitContext(ctx, s.recordPath(key), messageRecordLimit, func(raw []byte) ([]byte, error) {
		if raw == nil {
			return nil, errors.New("messages: notification Activity receipt missing")
		}
		var head struct{ Profile, Token string }
		if err := json.Unmarshal(raw, &head); err != nil {
			return nil, err
		}
		if head.Token != token {
			return raw, nil
		}
		if head.Profile == "messages-expired@1" {
			var expired messageExpiredRecord
			if err := messageStoredJSON(raw, &expired); err != nil {
				return nil, err
			}
			if expired.WaitingNoticePostFailure == nil || *expired.WaitingNoticePostFailure != failure {
				return raw, nil
			}
			expired.WaitingNoticePostFailure = nil
			return json.Marshal(expired)
		}
		if head.Profile != "messages-record@1" {
			return raw, nil
		}
		var current messageRecord
		if err := messageStoredJSON(raw, &current); err != nil {
			return nil, err
		}
		if !waitingNoticeFailurePending(&current) || *current.WaitingNoticePostFailure != failure {
			return raw, nil
		}
		current.WaitingNoticePostFailure.Reported = true
		return json.Marshal(current)
	})
	if err == nil {
		s.advance()
	}
	return err
}
