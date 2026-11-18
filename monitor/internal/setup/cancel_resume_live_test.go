package setup

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	api "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
)

func TestModelCancelThenInstallContinuesTheProvenBytes(t *testing.T) {
	f := newGroupFixture(t)
	f.plan.Assets = f.plan.Assets[:1]
	f.plan.DownloadBytes = f.plan.Assets[0].Download.Bytes
	f.plan.PeakBytes = 2 * f.plan.DownloadBytes
	name := f.plan.Assets[0].Path
	f.hold.Store(name)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	c := f.controller()
	if _, err := c.StartAccepted(ctx, f.approval()); err != nil {
		t.Fatal(err)
	}
	works := f.works(ctx, c)
	select {
	case <-f.held:
	case <-ctx.Done():
		t.Fatal("the download never started")
	}
	if err := c.Cancel(ctx); err != nil {
		t.Fatal(err)
	}
	for {
		if f.observe(ctx, works[0]).State == api.WorkStateCancelled {
			break
		}
		if ctx.Err() != nil {
			t.Fatal("the cancelled download never ended")
		}
		time.Sleep(50 * time.Millisecond)
	}
	if _, err := c.StartAccepted(ctx, f.approval()); err != nil {
		t.Fatalf("install after cancel: %v", err)
	}
	again := f.works(ctx, c)
	if again[0].Key == works[0].Key || again[0].Attempt != 0 {
		t.Fatalf("install after cancel reused cancelled work: %+v then %+v", works[0], again[0])
	}
	for {
		status := advanceAll(ctx, t, c)
		if phases(status)[Verified] == 1 {
			break
		}
		if phases(status)[Failed] != 0 {
			t.Fatalf("install after cancel failed: %+v", status.Assets)
		}
		if ctx.Err() != nil {
			t.Fatal("install after cancel never finished")
		}
		time.Sleep(50 * time.Millisecond)
	}
	f.mu.Lock()
	ranges := slices.Clone(f.ranges[name])
	f.mu.Unlock()
	if len(ranges) < 2 || ranges[1] != fmt.Sprintf("bytes=%d-", groupPrefix) {
		t.Fatalf("install after cancel did not continue from the proven prefix: %q", ranges)
	}
	if !slices.ContainsFunc(ranges, func(value string) bool { return value == "" }) {
		t.Fatalf("first download ranges: %q", ranges)
	}
}
