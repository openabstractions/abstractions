package main

import (
	"context"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-identity/listen"
)

func TestApplicationV3PresenceHoldNativeTimedRearmTakeoverAndRevoke(t *testing.T) {
	f := newApplicationV3GatewayFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), openTestWait(t))
	defer cancel()
	newSession := func() (*applications.ApplicationsClient, *listen.FrameSession) {
		t.Helper()
		session, err := f.keep(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { session.Close() })
		client := applications.NewApplicationsClient(localHostFixtureExchange(func(frame []byte) ([]byte, error) {
			return session.ExchangeFrameContext(ctx, frame)
		}))
		return client, session
	}
	readLease := func() (applicationLease, bool) {
		f.g.directory.mu.RLock()
		defer f.g.directory.mu.RUnlock()
		lease, exists := f.g.directory.instances[f.instance]
		return lease, exists
	}
	first, firstSession := newSession()
	initial, _ := readLease()
	if got, err := first.Hold("fixture", f.instance, 10); err != nil || got.Outcome != wire.ApplicationOutcomeApplied || got.Instance != f.instance {
		t.Fatalf("timed Hold: %+v %v", got, err)
	}
	rearmed, exists := readLease()
	if !exists || rearmed.hold != nil || !rearmed.deadline.After(initial.deadline) {
		t.Fatalf("timed Hold failed to restart its lease: %+v", rearmed)
	}
	type result struct {
		change wire.ApplicationChange
		err    error
	}
	startHold := func(client *applications.ApplicationsClient) <-chan result {
		answered := make(chan result, 1)
		go func() {
			change, err := client.Hold("fixture", f.instance, 30000)
			answered <- result{change: change, err: err}
		}()
		return answered
	}
	findHolder := func(previous *applicationPresenceHold, reply <-chan result) *applicationPresenceHold {
		t.Helper()
		for {
			lease, _ := readLease()
			if lease.hold != nil && lease.hold != previous {
				return lease.hold
			}
			select {
			case <-f.g.directory.presenceDeadlineChanged:
			case got := <-reply:
				t.Fatalf("Hold answered before taking custody: %+v %v", got.change, got.err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		}
	}
	waitAnswer := func(reply <-chan result, outcome wire.ApplicationOutcome) {
		t.Helper()
		select {
		case got := <-reply:
			if got.err != nil || got.change.Outcome != outcome {
				t.Fatalf("Hold: %+v %v, want %s", got.change, got.err, outcome)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	firstReply := startHold(first)
	firstOwner := findHolder(nil, firstReply)
	second, _ := newSession()
	secondReply := startHold(second)
	secondOwner := findHolder(firstOwner, secondReply)
	waitAnswer(firstReply, wire.ApplicationOutcomeApplied)
	if err := firstSession.Close(); err != nil {
		t.Fatal(err)
	}
	if lease, exists := readLease(); !exists || lease.hold != secondOwner {
		t.Fatal("closing the earlier session ended the takeover")
	}
	if err := f.g.policy.policy.Revoke(f.subject, ActionApplicationAnnounce, "app:fixture"); err != nil {
		t.Fatal(err)
	}
	if _, exists := readLease(); exists {
		t.Fatal("committed Rights change left the held instance live")
	}
	waitAnswer(secondReply, wire.ApplicationOutcomeForbidden)
	f.g.directory.mu.RLock()
	end := f.g.directory.presenceEnds["fixture\x00view"]
	f.g.directory.mu.RUnlock()
	if end.Kind != applicationPresenceLapsed {
		t.Fatalf("revoke did not record the existing presence lapse: %+v", end)
	}
}
