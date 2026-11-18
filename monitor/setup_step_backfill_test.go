package main

import (
	"context"
	"testing"

	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// A provider whose setup-info never answers holds no setup step: the
// installed-record backfill runs beside it.
func TestSetupStepIsNotHeldByAHangingProviderSetupInfo(t *testing.T) {
	personFolders(t)
	setup.UseUserState()
	started := make(chan struct{})
	original := setupReconcileProviderRecords
	setupReconcileProviderRecords = func(ctx context.Context) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}
	t.Cleanup(func() { setupReconcileProviderRecords = original })
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	if _, err := new(servicePanel).setupStep(ctx, nil, nil); err != nil {
		t.Logf("setup step: %v", err)
	}
	select {
	case <-started:
	case <-t.Context().Done():
		t.Fatal("the backfill never ran")
	}
}
