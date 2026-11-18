package main

import (
	"context"
	"errors"
	"log"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations/releases"
)

// retirePlacedCopy moves aside the helper an earlier core placed for the
// installed integration name, once its integration reported that the app's
// own settings start the installed helper. The copy stays while the agent
// enrollment of name names it or cannot be read; the next check tries again.
func (h *applicationsHost) retirePlacedCopy(ctx context.Context, name string) {
	entry, ok := integrations.ForHelper(name)
	if !ok {
		return
	}
	h.retireReplacedProducts(ctx, entry)
	err := retirePlaced(ctx, entry.Name, h.directory.placedEnrollment)
	if err != nil {
		log.Printf("applications: %s: the earlier helper copy stays: %v", name, err)
		if errors.Is(err, releases.ErrPlacedInUse) {
			h.forgetCheck(name)
		}
	}
}

// keepPlacedConnection keeps name's row connected after a failed connect
// while the helper copy an earlier core placed still serves the app: the
// connection the app's settings start keeps working. The row keeps the
// failed connect's cause: it reads couldn't check, and the last known
// connection stands.
func (h *applicationsHost) keepPlacedConnection(ctx context.Context, name string, cause error) {
	entry, ok := integrations.ForHelper(name)
	if !ok || !placedServes(ctx, entry.Name, h.directory.placedEnrollment) {
		return
	}
	log.Printf("applications: %s: connecting the installed helper failed; the earlier helper copy keeps the app connected: %v", name, cause)
	h.directory.connections.update(name, func(r *appConnection) {
		reason := r.Failure
		if reason == "" {
			reason = r.CheckReason
		}
		r.InProgress, r.Failure, r.Checked, r.CheckReason, r.Connected = false, "", false, reason, true
	})
}

// placedServes reports whether a placed helper copy serves the app; tests
// replace it.
var placedServes = releases.PlacedServes

// retirePlaced moves a placed helper copy aside; tests replace it.
var retirePlaced = releases.RetirePlaced

// placedEnrollment reads the agent enrollment of application for the
// placed-copy retirement. A name with no registration names no program; any
// other answer than a page is an enrollment that cannot be read.
func (d *applicationDirectory) placedEnrollment(ctx context.Context, application string) (string, bool, error) {
	result := d.currentAgentEnrollment(ctx, application)
	switch {
	case result.Outcome == applications.OutcomeUnknown:
		return "", false, nil
	case result.Outcome != applications.OutcomePage || result.Enrollment == nil:
		return "", false, errors.New("the agent enrollment answered " + result.Outcome.String())
	}
	return result.Enrollment.Program, result.Enrollment.State == applications.AgentEnrollmentStateEnrolled, nil
}
