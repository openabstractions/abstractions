package main

import (
	"context"
	"encoding/json"
	"testing"
	"testing/synctest"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	watch "github.com/openabstractions/abstraction-watch/go"
)

func TestHeldApplicationExpiryUsesSnapshotTimeWithoutAdvancingCursors(t *testing.T) {
	ctx := t.Context()
	d := registration1459Directory(t, t.TempDir())
	program := registration1459Program("held.exe")
	registration1459Publish(t, d, "fixture", program, "Fixture", "operator", "")
	now := time.Now().Truncate(time.Millisecond)
	d.now = func() time.Time { return now }
	const span = 30 * time.Second
	subject := rights.Subject{Account: d.owner, Program: program}
	presence := wire.ApplicationPresence{Application: "fixture", LeaseMs: span.Milliseconds()}
	process := identity.Process{PID: 7, StartTime: now.Add(-time.Minute), Generation: 1}
	held := d.announceFromProcess(ctx, subject, "desktop", &process, presence)
	timed := d.announceFromProcess(ctx, subject, "desktop", nil, presence)
	if held.Outcome != wire.ApplicationOutcomeApplied || timed.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("announces: %+v %+v", held, timed)
	}
	d.mu.Lock()
	hold, change := d.installPresenceHoldLocked(subject, "desktop", "fixture", held.Instance, process)
	d.mu.Unlock()
	if hold == nil || change.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("hold: %+v", change)
	}
	g := &applicationV3Gateway{directory: d, epoch: d.epoch}
	reader := applicationV3Caller{subject: rights.Subject{Account: d.owner, Program: "reader"}}
	read := func(wantTimed time.Time) (string, string) {
		t.Helper()
		v2 := d.observe(ctx, reader.subject, "", 0)
		views, _, _, outcome := d.applicationV3Snapshot(ctx, reader.subject, "fixture")
		if v2.Outcome != wire.ApplicationOutcomePage || len(v2.Applications) != 1 || v2.Cursor == "" {
			t.Fatalf("v2 page: %+v", v2)
		}
		if outcome != wire.ApplicationOutcomePage || len(views) != 1 {
			t.Fatalf("v3 reading: %v %+v", outcome, views)
		}
		view := views[0]
		// The inert registry fixture owns the application projection but
		// has no native registration wire record. Exercise the same
		// stable-row cursor and response projection with its real instances.
		reading := registration.ApplicationReading{Name: view.Name, ManifestDigest: view.ManifestDigest, Instances: view.Instances}
		rows := []registration.Registration{{
			Source: registration.SourceOperator, State: registration.StateEnabled,
			IdentityEvidence: registration.IdentityEvidenceProgram, Verification: registration.VerificationVerified,
			Applications: []registration.ApplicationReading{reading},
		}}
		if _, err := json.Marshal(rows); err != nil {
			t.Fatalf("v3 cursor fixture: %v", err)
		}
		v3Cursor := g.rowsCursor(reader, "fixture", rows)
		view.heldExpiries.apply(reading.Instances)
		for _, instances := range [][]wire.ApplicationInstance{
			v2.Applications[0].Instances, reading.Instances,
		} {
			actual := map[string]int64{}
			for _, instance := range instances {
				actual[instance.Instance] = instance.ExpiresUnixMs
			}
			if len(instances) != 2 || actual[held.Instance] != now.Add(span).UnixMilli() ||
				actual[timed.Instance] != wantTimed.UnixMilli() {
				t.Fatalf("shown expiries: %+v at %v, timed deadline %v", instances, now, wantTimed)
			}
		}
		return v2.Cursor, v3Cursor
	}
	timedDeadline := now.Add(span)
	v2Before, v3Before := read(timedDeadline)
	now = now.Add(7 * time.Second)
	if v2, v3 := read(timedDeadline); v2 != v2Before || v3 != v3Before {
		t.Fatal("snapshot time changed a cursor")
	}
	presence.Instance = timed.Instance
	if renewed := d.announceFromProcess(ctx, subject, "desktop", nil, presence); renewed.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("timed renewal: %+v", renewed)
	}
	timedDeadline = now.Add(span)
	v2Timed, v3Timed := read(timedDeadline)
	if v2Timed == v2Before || v3Timed == v3Before {
		t.Fatal("actual timed renewal did not change both cursors")
	}
	d.mu.Lock()
	change = d.settlePresenceHoldLocked(hold, wire.ApplicationOutcomeApplied)
	d.mu.Unlock()
	if change.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("timed Hold renewal: %+v", change)
	}
	if v2, v3 := read(timedDeadline); v2 == v2Timed || v3 == v3Timed {
		t.Fatal("applied Hold renewal did not change both cursors")
	}
}

func TestParkedApplicationObserveUsesRealLeaseDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		subject := rights.Subject{Account: "owner", Program: "reader"}
		leaseWindow := watch.MaxWait + watch.MaxWait/2
		leaseEnd := time.Now().Add(leaseWindow)
		d := &applicationDirectory{
			owner: subject.Account, epoch: "epoch", now: time.Now,
			changed: make(chan struct{}), gate: watch.NewGate(2),
			decide:      func(context.Context, rights.Subject, string, string) (bool, error) { return true, nil },
			descriptors: map[string]wire.ApplicationDescriptor{"fixture": {Name: "fixture", Title: "Fixture"}},
			instances: map[string]applicationLease{
				"timed": {application: "fixture", deadline: leaseEnd, value: wire.ApplicationInstance{Instance: "timed", ExpiresUnixMs: leaseEnd.UnixMilli()}},
				"held":  {application: "fixture", hold: &applicationPresenceHold{}, value: wire.ApplicationInstance{Instance: "held"}},
			},
		}
		start := func(ctx context.Context, cursor string) <-chan wire.ApplicationPage {
			done := make(chan wire.ApplicationPage, 1)
			go func() { done <- d.observe(ctx, subject, cursor, watch.MaxWait.Milliseconds()) }()
			return done
		}
		read := func(done <-chan wire.ApplicationPage) wire.ApplicationPage {
			t.Helper()
			select {
			case page := <-done:
				return page
			default:
				t.Fatal("Observe was still waiting")
				return wire.ApplicationPage{}
			}
		}
		stillWaiting := func(done <-chan wire.ApplicationPage) {
			t.Helper()
			select {
			case page := <-done:
				t.Fatalf("parked Observe returned before its real deadline or a source change: %+v", page)
			default:
			}
		}
		initial, _, expiry := d.snapshot(ctx, subject)
		if !expiry.Equal(leaseEnd) || initial.Cursor == "" {
			t.Fatalf("initial page or expiry: %+v at %v", initial, expiry)
		}
		d.mu.RLock()
		instances, _, v3Expiry := d.applicationV3InstancesLocked("fixture", time.Now())
		d.mu.RUnlock()
		if !v3Expiry.Equal(leaseEnd) || len(instances) != 2 {
			t.Fatalf("v3 lease projection: %+v at %v", instances, v3Expiry)
		}
		parked := watch.WithParkedWait(ctx, time.Time{})
		plainResult := start(ctx, initial.Cursor)
		parkedResult := start(parked, initial.Cursor)
		synctest.Wait()
		time.Sleep(watch.MaxWait + time.Second)
		synctest.Wait()
		if plain := read(plainResult); plain.Outcome != wire.ApplicationOutcomePage || plain.Cursor != initial.Cursor {
			t.Fatalf("legacy Observe changed at its wait end: %+v", plain)
		}
		stillWaiting(parkedResult)

		time.Sleep(time.Until(leaseEnd))
		synctest.Wait()
		updated := read(parkedResult)
		if updated.Outcome != wire.ApplicationOutcomePage || updated.Cursor == initial.Cursor || len(updated.Applications) != 1 ||
			len(updated.Applications[0].Instances) != 1 || updated.Applications[0].Instances[0].Instance != "held" {
			t.Fatalf("parked Observe did not read the actual timed lapse: %+v", updated)
		}
		onlyHeld := start(parked, updated.Cursor)
		synctest.Wait()
		time.Sleep(watch.MaxWait + time.Second)
		synctest.Wait()
		stillWaiting(onlyHeld)
		cancel()
		synctest.Wait()
		if ended := read(onlyHeld); ended.Outcome != wire.ApplicationOutcomeUnavailable {
			t.Fatalf("closing a parked observer: %+v", ended)
		}
	})
}
