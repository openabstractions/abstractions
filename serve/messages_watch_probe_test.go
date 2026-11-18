package main

import (
	"context"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
)

// messageIsWatching reports a body or headers Wait of this chat in flight.
// Tests use it to know a Wait is parked; reach and receipts no longer read it.
func (h *applicationsHost) messageIsWatching(ctx context.Context, account, program, contextName string) bool {
	h.messageWatchMu.Lock()
	watches := make([]*nativeMessageWatch, 0, len(h.messageWatches))
	for w := range h.messageWatches {
		if w.actor.Account == account && w.actor.Program == program && w.actor.Context == contextName {
			watches = append(watches, w)
		}
	}
	h.messageWatchMu.Unlock()
	for _, w := range watches {
		if w.ctx.Err() != nil {
			continue
		}
		peer, subject, _, _, err := nativeInboxPeer(w.pin, h.directory.now())
		if err != nil || subject.Account != account {
			continue
		}
		info, allowed, err := h.directory.captureApplicationAgent(ctx, peer, w.actor.Application)
		if err == nil && allowed && oasetup.SamePrograms(info.Image.Program, program) && sameNativeInboxAdmission(w.admission, info) {
			h.messageWatchMu.Lock()
			_, pending := h.messageWatches[w]
			current := pending && w.ctx.Err() == nil
			h.messageWatchMu.Unlock()
			if current {
				return true
			}
		}
	}
	return false
}
