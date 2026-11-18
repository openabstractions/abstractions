package main

import (
	"context"

	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	watch "github.com/openabstractions/abstraction-watch/go"
)

// Rights and directory edits wake the existing gate after publication. Each
// wait uses its own current authority and storage checks before answering.
// Each committed rights change also decides every running woken turn again
// and ends the ones it refuses before the edit replies (RIGHTS-R23).
func (h *applicationsHost) followMessageChanges(ctx context.Context) func() {
	d, store := h.directory, h.messages
	recheck := watch.NewRecheck(ctx, 0, func(context.Context) { store.advance() })
	d.mu.Lock()
	d.messageRecheck = recheck
	d.messageProgressChanged = func(receiver string) {
		if receiver == "" {
			store.progress.publish(true, false)
		} else {
			store.progress.receiverChanged(receiver)
		}
	}
	d.unlock()
	remove := h.messageRights.policy.OnChange(func() {
		recheck.Request()
		store.progress.publish(true, false)
	})
	h.messageRights.fullTools.onSwept(func() { store.progress.publish(true, false) })
	// A moved image pin decides every waiting message again with a fresh
	// reading of its sender. OnChange reports pin saves too, but its report
	// is bounded in rounds and shared with every edit; PinMoved is called for
	// each move, so a message waiting only for its sender's pin wakes for it.
	removePinMoves := h.messageRights.pinMoves.follow(func(rights.Subject) {
		store.progress.publish(true, false)
	})
	// A committed rights edit ends every retained agent admission inside the
	// edit's own path (architect ruling 2026-11-28, agent admission reuse).
	removeAdmissions := h.messageRights.policy.OnChangeChecked(func() error {
		d.agentAdmissionChangedElsewhere()
		return nil
	})
	stopTurns := func() {}
	if owned := d.messageStartOwned; owned != nil {
		stopTurns = recheckRightsOnChange(h.messageRights, owned.recheckTurns)
	}
	return func() {
		h.messageRights.fullTools.onSwept(nil)
		stopTurns()
		removeAdmissions()
		removePinMoves()
		remove()
		d.mu.Lock()
		d.messageRecheck = nil
		d.messageProgressChanged = nil
		d.unlock()
		recheck.Stop()
	}
}
