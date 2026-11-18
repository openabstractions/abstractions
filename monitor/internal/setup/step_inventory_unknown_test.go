package setup

import (
	"context"
	"testing"
	"time"
)

// An inventory that cannot answer is asked again within LocalCheckBound,
// with one notice, and the download is offered at the bound. Each lookup
// carries a deadline no later than the bound.
func TestStepOffersTheDownloadWhenTheInventoryStaysUnknown(t *testing.T) {
	w := newStepWorld(t)
	s := w.step()
	clock := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	s.Owners.Now = func() time.Time { return clock }
	asked := 0
	s.Owners.Local = func(ctx context.Context, plan ModelPlan, _ *StepLocal) (StepLookup, error) {
		asked++
		if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > LocalCheckBound(plan.DownloadBytes) {
			t.Errorf("lookup deadline %v, %v", deadline, ok)
		}
		return StepLookup{Unknown: true}, nil
	}
	s.Owners.Wait = func(context.Context) error {
		clock = clock.Add(10 * time.Second)
		w.transfer.state = "complete"
		return nil
	}
	if outcome, err := s.Run(t.Context()); err != nil || outcome != stepSetUp || w.transfer.reserves != 1 {
		t.Fatalf("run = %q, %v reserves %d", outcome, err, w.transfer.reserves)
	}
	checks := 0
	for _, n := range w.notices {
		if n.Body == "Checking a copy already on this PC." {
			checks++
		}
	}
	if checks != 1 || asked < 3 {
		t.Fatalf("checks %d, asked %d", checks, asked)
	}
}
