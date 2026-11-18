package main

import (
	"context"
	"errors"
	"time"
)

// Focused tests drive one reconciliation pass directly.
func (h *applicationsHost) messageProgressTick(failing string) string {
	return h.reportMessageResult(failing, "live progress", h.progressMessages(h.ctx))
}

// This helper drives focused audit fixtures without a real host.
func (h *applicationsHost) runMessageProgress(ticks <-chan time.Time) {
	failing := ""
	for {
		select {
		case <-h.ctx.Done():
			return
		case <-ticks:
			failing = h.messageProgressTick(failing)
		}
	}
}

// Focused custody fixtures can drive the shared per-occurrence reconciler,
// without starting Serve or waiting for the real worker's absolute deadlines.
func (h *applicationsHost) progressMessages(ctx context.Context) error {
	s := h.messages
	if h.directory != nil && h.directory.lock(ctx) {
		h.directory.expireLocked()
		h.directory.unlock()
	}
	due := messageProgressDeadlines{
		forward:      make(map[messageExpiryIdentity]int64),
		forwardRetry: make(map[messageExpiryIdentity]int),
	}
	pass := newMessageProgressPass()
	var result error
	for i, ref := range s.expiry.progressRefs() {
		if ctx.Err() != nil {
			return errors.Join(result, ctx.Err())
		}
		if s.inspect != nil {
			s.inspect("progress_record", i)
		}
		row, err := h.progressMessageRecord(ctx, ref, pass)
		if row.record != nil && row.record.Forward != nil && row.record.Delivery == nil && !row.record.Alias {
			due.forward[expiryIdentity(ref)] = row.record.Forward.NextObserveAt
		}
		result = errors.Join(result, err)
	}
	forwardErr, _ := h.observeDueMessageForwards(ctx, &due)
	return errors.Join(result, forwardErr)
}
