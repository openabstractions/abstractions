package main

import (
	"context"
	"errors"
	"testing"
)

// An attempt whose caller has gone still has its provider config grants
// reconciled: the runtime-owned worker runs the pass under the runtime's
// lifetime, and a failed pass is reported and runs again on the next attempt.
func TestProviderConfigAttemptWithALostCallerIsReconciledByTheWorker(t *testing.T) {
	d := registration1459Directory(t, t.TempDir())
	passes := make(chan error, 4)
	fail := true
	unavailable := errors.New("rights unavailable")
	d.programConfigReconcile = func(ctx context.Context, _ map[appliedRule]bool, _ func() error) error {
		if err := ctx.Err(); err != nil {
			passes <- err
			return err
		}
		if _, hasDeadline := ctx.Deadline(); hasDeadline {
			err := errors.New("provider Config worker set its own deadline")
			passes <- err
			return err
		}
		if fail {
			fail = false
			passes <- unavailable
			return unavailable
		}
		passes <- nil
		return nil
	}
	reports := make(chan error, 4)
	d.programConfigReport = func(err error) { reports <- err }
	stop := d.followProviderConfig(t.Context())
	defer stop()

	pass := func() error {
		t.Helper()
		select {
		case err := <-passes:
			return err
		case <-t.Context().Done():
			t.Fatal("the worker ran no reconciliation")
		}
		return nil
	}
	lost, cancel := context.WithCancel(t.Context())
	cancel()
	d.reconcileProviderConfigAttempt(lost)
	if err := pass(); !errors.Is(err, unavailable) {
		t.Fatalf("the first pass read %v", err)
	}
	select {
	case <-reports:
	case <-t.Context().Done():
		t.Fatal("the failed pass was not reported")
	}
	d.reconcileProviderConfigAttempt(lost)
	if err := pass(); err != nil {
		t.Fatalf("the next attempt's pass read %v", err)
	}
}
