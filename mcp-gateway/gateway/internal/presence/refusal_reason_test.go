package presence

import (
	"fmt"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// TestRefusalReasonReadsAnInboxRefusal: a refused inbox open carries the
// runtime's reason word into the parked line.
func TestRefusalReasonReadsAnInboxRefusal(t *testing.T) {
	err := At(StepInboxOpen, fmt.Errorf("open: %w", &InboxOutcomeError{Outcome: messages.OutcomeForbidden, Reason: "app:not_turned_on"}))
	if got := RefusalReason(err); got != "app:not_turned_on" {
		t.Fatalf("reason %q", got)
	}
}
