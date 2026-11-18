package main

import (
	"context"
	"errors"
	"strconv"
	"strings"

	awire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
)

// The old pause's own retained notice may still be live after upgrading.
// Withdraw only that exact native runtime notification. Book preserves
// its terminal history and fences the original poster in the transaction.
func (h *applicationsHost) withdrawLegacyMessagePauses(ctx context.Context) error {
	a := h.messageNotices
	if h.messages == nil || a == nil || a.book == nil || a.rights == nil {
		return nil
	}
	program := a.rights.self().Program
	rows, _, err := a.book.NotificationHistory()
	if err != nil {
		return err
	}
	var first error
	for _, row := range rows {
		if !samePrograms(row.Program, program) || !legacyMessagePauseNotice(row, h.messages.now().UnixMilli()) {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		_, err := a.book.WithdrawOwnNotification(a.scope, row.Request.RequestRef, program, func(poster string) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if !samePrograms(poster, a.rights.self().Program) || !samePrograms(poster, program) {
				return errors.New("messages: legacy pause poster changed")
			}
			return nil
		})
		if err != nil && first == nil {
			first = err
		}
	}
	return first
}

func legacyMessagePauseNotice(row awire.NotificationRecord, now int64) bool {
	q := row.Request
	if row.State != awire.NotificationStatePosted && row.State != awire.NotificationStateScheduled ||
		q.ExpiresMs <= now || q.RequestRef.ReplayUntilMs != q.ExpiresMs || q.Title != "Messages paused" ||
		q.Delivery != awire.NotificationDeliveryNow || !strings.Contains(q.Body, "20 messages in an hour.") ||
		len(q.Actions) != 1 || q.Actions[0].ID != "resume" || q.Actions[0].Title != "Resume" || q.Actions[0].Activation != awire.NotificationActivationApp {
		return false
	}
	tag, tagOK := strings.CutPrefix(q.Tag, "message-pair-")
	key, refOK := strings.CutPrefix(q.RequestRef.Key, "message-pair-")
	digest, expires, ok := strings.Cut(key, "-")
	return tagOK && refOK && ok && agentHex(tag, 12) && agentHex(digest, 12) && expires == strconv.FormatInt(q.ExpiresMs, 10)
}
