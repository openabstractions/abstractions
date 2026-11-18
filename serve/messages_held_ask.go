package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
)

// askHeldMessagesAtStart asks the person once for every message that waits
// for a permission and has no open question, such as one whose question could
// not be shown before the runtime stopped. Each message is decided first: one
// the person allowed is released and one under a saved Never is refused,
// with no question. A pending question for the same sender and receiver is
// joined, a question the person answered is kept, a message that expired or
// waits for its sender's or receiver's changed program is passed over, and a
// receiver that is turned off is asked nothing.
func (h *applicationsHost) askHeldMessagesAtStart(ctx context.Context) {
	if h == nil || h.messages == nil || h.messageRights == nil || h.messageRights.firstUse == nil {
		return
	}
	entries, err := os.ReadDir(filepath.Dir(h.messages.recordPath("x")))
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			slog.Warn("messages: held messages were not read at start", "error", err)
		}
		return
	}
	asked := map[string]bool{}
	pass := newMessageProgressPass()
	for _, entry := range entries {
		if ctx.Err() != nil {
			return
		}
		key, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok {
			continue
		}
		record, err := h.messages.readRecord(ctx, key)
		if err != nil || record == nil || !record.Held || record.Refused || record.Alias || record.Control || record.Lost || record.Actor.Remote != nil {
			continue
		}
		if record.ExpiresUnixMs <= h.messages.now().UnixMilli() {
			continue
		}
		state, _, err := h.reconcileMessageStateIn(ctx, key, record, pass)
		if errors.Is(err, errMessageSenderWaits) || errors.Is(err, errMessageReceiverFollowing) {
			continue
		}
		if err != nil {
			slog.Warn("messages: a held message was not decided at start", "message", key, "error", err)
			continue
		}
		if !state.Held || state.Refused {
			continue
		}
		request, err := decodeRetainedMessageRequest(record.Spec)
		if err != nil {
			continue
		}
		sender, err := h.messageSenderOf(ctx, pass, record)
		if err != nil {
			slog.Warn("messages: a held message's sender was not read at start", "message", key, "error", err)
			continue
		}
		subject := messageSubject(record, sender.image, sender.moved)
		pair := subject.Account + "\x00" + subject.Program + "\x00" + request.To
		if asked[pair] {
			continue
		}
		asked[pair] = true
		// A question the person answered, Not now included, stays answered;
		// one that expired unanswered or was never shown is asked.
		if answered := h.messageRights.firstUseAnswered; answered != nil {
			if done, err := answered(subject, ActionApplicationMessage, request.To); err != nil {
				slog.Warn("messages: a held message's question was not read at start", "message", key, "error", err)
				continue
			} else if done {
				continue
			}
		}
		if h.messageRights.firstUse(ctx, subject, messagePublisher(subject, sender.image, sender.enrolled), ActionApplicationMessage, request.To) == "" {
			slog.Info("messages: a held message has no question at start", "message", key)
		}
	}
}
