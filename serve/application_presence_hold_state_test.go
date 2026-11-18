package main

import (
	"os"
	"strconv"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	identity "github.com/openabstractions/abstraction-identity"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	watch "github.com/openabstractions/abstraction-watch/go"
)

func TestApplicationPresenceHoldCustodyAndCapacity(t *testing.T) {
	now := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	const leaseSpan = 30 * time.Second
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	subject := rights.Subject{Program: program, Account: "fixture-account"}
	process := identity.Process{PID: 4321, StartTime: now.Add(-time.Hour), Generation: 1}
	d := &applicationDirectory{
		instances: make(map[string]applicationLease), now: func() time.Time { return now },
		changed: make(chan struct{}), gate: watch.NewGate(1),
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	for i := 0; i <= applicationPresenceHoldLimit; i++ {
		instance := strconv.Itoa(i)
		d.instances[instance] = applicationLease{
			application: "fixture", session: "desktop", owner: subject, announcer: &process,
			deadline: now.Add(leaseSpan), leaseSpan: leaseSpan,
			value: wire.ApplicationInstance{Instance: instance, Contexts: []wire.ApplicationContext{{Name: "context"}}},
		}
	}
	install := func(instance string) (*applicationPresenceHold, wire.ApplicationChange) {
		t.Helper()
		return d.installPresenceHoldLocked(subject, "desktop", "fixture", instance, process)
	}
	first, got := install("0")
	if first == nil || got.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal(got)
	}
	for i := 1; i < applicationPresenceHoldLimit; i++ {
		if hold, result := install(strconv.Itoa(i)); hold == nil || result.Outcome != wire.ApplicationOutcomeApplied {
			t.Fatalf("hold %d: %+v", i, result)
		}
	}
	if hold, result := install("32"); hold != nil || result.Outcome != wire.ApplicationOutcomeUnavailable || result.Reason != "hold_limit" {
		t.Fatalf("33rd hold: %+v", result)
	}
	if hold, result := d.installPresenceHoldLocked(subject, "desktop", "fixture", "0", identity.Process{PID: process.PID, StartTime: now, Generation: process.Generation}); hold != nil || result.Outcome != wire.ApplicationOutcomeForbidden {
		t.Fatalf("another process occurrence: %+v", result)
	}
	second, got := install("0")
	if second == nil || got.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal(got)
	}
	select {
	case <-first.done:
		if first.result.Outcome != wire.ApplicationOutcomeApplied || first.result.Instance != "0" {
			t.Fatal(first.result)
		}
	default:
		t.Fatal("takeover left the previous call waiting")
	}
	d.settlePresenceHoldLocked(first, wire.ApplicationOutcomeStale)
	now = now.Add(time.Minute)
	d.expireLocked()
	if lease := d.instances["0"]; lease.hold != second || lease.expiredAt(now) {
		t.Fatal("earlier call close or old lease deadline ended the successor")
	}
	if _, exists := d.instances["32"]; exists {
		t.Fatal("unheld legacy instance survived its deadline")
	}
	if result := d.settlePresenceHoldLocked(second, wire.ApplicationOutcomeApplied); result.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal(result)
	}
	if lease := d.instances["0"]; lease.hold != nil || !lease.deadline.Equal(now.Add(leaseSpan)) {
		t.Fatalf("timed Hold did not restart the announced lease: %+v", lease)
	}
	now = now.Add(time.Second)
	last, got := install("0")
	if last == nil {
		t.Fatal(got)
	}
	if result := d.settlePresenceHoldLocked(last, wire.ApplicationOutcomeForbidden); result.Outcome != wire.ApplicationOutcomeForbidden {
		t.Fatal(result)
	}
	if _, exists := d.instances["0"]; exists {
		t.Fatal("forbidden Hold left the instance live")
	}
	if end := d.presenceEnds["fixture\x00context"]; end.Kind != applicationPresenceLapsed || !end.At.Equal(now) {
		t.Fatalf("held instance did not record a lapse: %+v", end)
	}
}
