package oasetup

import (
	"context"
	"testing"
	"time"
)

// TestHeldStartLeavesFallbackBudget: a held start that uses all of its time
// still leaves the ordinary activation the reserve of the caller's budget.
func TestHeldStartLeavesFallbackBudget(t *testing.T) {
	parent, cancel := context.WithTimeout(t.Context(), serviceCommandBudget)
	defer cancel()
	outer, _ := parent.Deadline()
	held, cancelHeld := heldStartContext(parent)
	defer cancelHeld()
	inner, ok := held.Deadline()
	if !ok {
		t.Fatal("the held start has no deadline")
	}
	if left := outer.Sub(inner); left < fallbackStartReserve {
		t.Fatalf("the fallback keeps %v of the caller's budget, want at least %v", left, fallbackStartReserve)
	}
	short, cancelShort := context.WithDeadline(t.Context(), time.Now().Add(fallbackStartReserve))
	defer cancelShort()
	shortOuter, _ := short.Deadline()
	heldShort, cancelHeldShort := heldStartContext(short)
	defer cancelHeldShort()
	shortInner, _ := heldShort.Deadline()
	if shortOuter.Sub(shortInner) <= 0 || !shortInner.After(time.Now()) {
		t.Fatalf("a short budget is not split between the held start and the fallback")
	}
}
