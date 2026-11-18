package main

import (
	"context"
	"errors"
	"strconv"
	"time"

	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
)

func (a *messageAudit) appendLoopStop(c messageLoopConversation, stop messageLoopStop) error {
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return errors.New("messages: audit is closed")
	}
	sink := a.sink
	a.mu.Unlock()
	at := strconv.FormatInt(stop.StoppedAt, 10)
	// Activity joins this stable ID on a lost append acknowledgment. An
	// archive transition records no message body or body fingerprint here.
	return sink.Write(logstore.Record{Schema: logstore.SchemaVersion, Time: logstore.At(time.UnixMilli(stop.StoppedAt)),
		Level: logstore.LevelInfo, Msg: "Application message", Attrs: map[string]string{
			"oa_message": "1", "message_id": "loop-" + stop.StopID, "account": c.Account, "metadata_only": "1",
			"from": "app:" + stop.FirstApplication, "from_program": c.First.Program, "from_context": stop.FirstContext,
			"to": "app:" + stop.SecondApplication, "to_program": c.Second.Program, "to_context": stop.SecondContext,
			"stopped_at": at, "updated_at": at, "kind": "reply", "outcome": "loop", "conversation": c.Thread,
			"loop_replies": strconv.Itoa(stop.Replies),
		}})
}

// Activity writes outside directory, queue, and conversation CAS custody.
// The per-runtime append owner avoids simultaneous projections. Durable
// report IDs make an interrupted append replay the same Activity event.
func (h *applicationsHost) flushMessageLoopActivity(ctx context.Context) error {
	s := h.messages
	if h.messageAudit == nil || !s.loopReportsDirty.Load() {
		return nil
	}
	if !s.loopReportMu.TryLock() {
		return nil
	}
	defer s.loopReportMu.Unlock()
	if !s.loopReportsDirty.Swap(false) {
		return nil
	}
	err := s.forMessageLoops(ctx, func(key string, row *messageLoopState) error {
		for _, stop := range row.Reports {
			if err := h.messageAudit.appendLoopStop(row.Conversation, stop); err != nil {
				return err
			}
			if err := s.markLoopActivity(ctx, key, stop.StopID); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		s.loopReportsDirty.Store(true)
	}
	return err
}

func (s *messageStore) markLoopActivity(ctx context.Context, key, stopID string) error {
	return s.withMessageLoop(ctx, key, func() error {
		row, err := s.readLoopState(ctx, key)
		if err != nil || row == nil {
			return err
		}
		for i, report := range row.Reports {
			if report.StopID == stopID {
				row.Reports = append(row.Reports[:i], row.Reports[i+1:]...)
				return s.writeLoopState(ctx, key, row)
			}
		}
		return nil
	})
}
