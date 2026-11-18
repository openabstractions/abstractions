package main

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
)

const (
	presenceWatchFixtureLease = 50 * time.Millisecond
	// The native expiry test took 50 ms; allow 100 times that for scheduling under load.
	presenceWatchFixtureBudget = 100 * presenceWatchFixtureLease
)

func TestNativeInboxWatchParksWithoutWork(t *testing.T) {
	now := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	d := &applicationDirectory{instances: make(map[string]applicationLease)}
	b := &nativeInboxBook{d: d}
	if plan := b.planWatchLocked(now); plan.armed {
		t.Fatalf("empty roster armed a wake: %+v", plan)
	}
	d.instances["first"] = applicationLease{deadline: now.Add(time.Second)}
	d.instances["later"] = applicationLease{deadline: now.Add(time.Minute)}
	if plan := b.planWatchLocked(now); plan.delay != time.Second || !plan.armed {
		t.Fatalf("legacy roster did not use its earliest deadline: %+v", plan)
	}
	delete(d.instances, "first")
	if plan := b.planWatchLocked(now); plan.delay != time.Minute || !plan.armed {
		t.Fatalf("the removed earliest lease still owns the timer: %+v", plan)
	}
}

func TestNativeInboxWatchUsesLegacyDeadlineAndParksHealthyPins(t *testing.T) {
	now := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	for _, custody := range []string{"live", "retired"} {
		t.Run(custody, func(t *testing.T) {
			const early = nativeInboxLivenessTick / 4
			d := &applicationDirectory{instances: map[string]applicationLease{
				"early": {deadline: now.Add(early)},
			}}
			b := &nativeInboxBook{d: d}
			pins := map[string]*nativeInbox{"source": {}}
			if custody == "live" {
				b.rows = pins
			} else {
				b.retired = pins
			}
			plan := b.planWatchLocked(now)
			if !plan.armed || plan.delay != early {
				t.Fatalf("earlier legacy deadline did not own the timer: %+v", plan)
			}
			delete(d.instances, "early")
			if plan = b.planWatchLocked(now.Add(early)); plan.armed {
				t.Fatalf("pin without an evidence deadline armed a healthy timer: %+v", plan)
			}
		})
	}
}

func startPresenceWatchTest(t *testing.T, clock func() time.Time) (*applicationDirectory, *nativeInboxBook, <-chan applicationPresenceEnd) {
	t.Helper()
	serving, stop := context.WithCancel(t.Context())
	lapsed := make(chan applicationPresenceEnd, 2)
	d := &applicationDirectory{
		now:       clock,
		instances: make(map[string]applicationLease),
		presenceLapsed: func(_, application, context string, at time.Time) {
			lapsed <- applicationPresenceEnd{Application: application, Context: context, At: at}
		},
	}
	b := &nativeInboxBook{d: d, done: make(chan struct{}), wake: make(chan struct{}, 1)}
	d.nativeInboxes = b
	go b.watch(serving)
	t.Cleanup(func() {
		stop()
		<-b.done
	})
	return d, b, lapsed
}

func legacyPresenceTestLease(name string, deadline time.Time) applicationLease {
	return applicationLease{application: name, deadline: deadline, value: wire.ApplicationInstance{
		Instance: name, Contexts: []wire.ApplicationContext{{Name: "context"}},
	}}
}

func TestNativeInboxWatchLapsesLegacyPresenceAtItsOwnDeadline(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), presenceWatchFixtureBudget)
	defer cancel()
	start := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	var offset atomic.Int64
	clock := func() time.Time { return start.Add(time.Duration(offset.Load())) }
	d, b, lapsed := startPresenceWatchTest(t, clock)
	d.mu.Lock()
	d.instances["old"] = legacyPresenceTestLease("old", start.Add(time.Hour))
	d.instances["renewed"] = legacyPresenceTestLease("renewed", start.Add(2*time.Hour))
	d.wakeInboxPresenceLocked()
	d.mu.Unlock()
	advance := func(elapsed time.Duration, want string) {
		t.Helper()
		d.mu.Lock()
		offset.Store(int64(elapsed))
		d.wakeInboxPresenceLocked()
		d.mu.Unlock()
		select {
		case got := <-lapsed:
			if got.Application != want || !got.At.Equal(start.Add(elapsed)) {
				t.Fatalf("expired %q at %v, want %q at %v", got.Application, got.At, want, start.Add(elapsed))
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	advance(time.Hour, "old")
	d.mu.RLock()
	_, stillPresent := d.instances["renewed"]
	d.mu.RUnlock()
	if !stillPresent {
		t.Fatal("a later valid presence lapsed with the earlier lease")
	}
	advance(2*time.Hour, "renewed")
	d.mu.RLock()
	plan := b.planWatchLocked(clock())
	d.mu.RUnlock()
	if plan.armed {
		t.Fatal("the empty roster still has a scheduled wake")
	}
}

func TestNativeInboxWatchArmsFutureLegacyDeadline(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), presenceWatchFixtureBudget)
	defer cancel()
	d, _, lapsed := startPresenceWatchTest(t, time.Now)
	d.mu.Lock()
	deadline := time.Now().Add(presenceWatchFixtureLease)
	d.instances["future"] = legacyPresenceTestLease("future", deadline)
	d.wakeInboxPresenceLocked()
	d.mu.Unlock()
	select {
	case got := <-lapsed:
		if got.Application != "future" || got.At.Before(deadline) {
			t.Fatalf("expired %q at %v, want future lease at or after %v", got.Application, got.At, deadline)
		}
	case <-ctx.Done():
		t.Fatalf("future lease did not lapse without another roster update: %v", ctx.Err())
	}
}
