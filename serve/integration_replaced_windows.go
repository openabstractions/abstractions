package main

import (
	"context"
	"log"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
)

// retireReplacedProducts removes this account's per-user products that the
// catalogue entry's package replaces, once that package is installed for
// the machine and the app connected. A copy whose folder holds the helper
// the app's registration names stays. After a removal the next check runs
// at once and repairs settings that named the removed files. What stays is
// one log line; the next check tries again.
func (h *applicationsHost) retireReplacedProducts(ctx context.Context, entry applications.Integration) {
	// An entry that replaces no package has nothing to remove: its check
	// reads no enrollment and no installer records.
	if len(entry.Replaces) == 0 {
		return
	}
	helper, _, err := h.directory.placedEnrollment(ctx, entry.Name)
	if err != nil {
		log.Printf("applications: %s: an earlier package stays installed for this account: %v", entry.Name, err)
		return
	}
	removed, err := oasetup.RetireReplacedProducts(ctx, entry.Name, entry.Replaces, helper)
	if err != nil {
		log.Printf("applications: %s: an earlier package stays installed for this account: %v", entry.Name, err)
	}
	if removed > 0 {
		h.checkAgainNow(entry.Name)
	}
}
