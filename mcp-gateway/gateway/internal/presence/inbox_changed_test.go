package presence

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
)

type countingDirectory struct{ announces atomic.Int32 }

func (d *countingDirectory) Announce(context.Context, wire.ApplicationPresence) (wire.ApplicationChange, error) {
	d.announces.Add(1)
	return wire.ApplicationChange{Outcome: wire.ApplicationOutcomeApplied, Instance: "instance-1"}, nil
}

func (d *countingDirectory) Withdraw(context.Context, string, string) (wire.ApplicationChange, error) {
	return wire.ApplicationChange{Outcome: wire.ApplicationOutcomeApplied}, nil
}

// TestInboxChangedOpensTheHeldInboxWithoutAnnouncing: a held presence whose
// inbox status changes (a chat's new title) opens its inbox again over the
// same instance and announces nothing new.
func TestInboxChangedOpensTheHeldInboxWithoutAnnouncing(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	directory := &countingDirectory{}
	opens := make(chan string, 4)
	open := func(_ context.Context, instance, _ string) error {
		opens <- instance
		return nil
	}
	changed := make(chan struct{}, 1)
	policy := Policy{
		Hold: func(ctx context.Context, _ wire.ApplicationPresence) (time.Time, wire.ApplicationChange, error) {
			<-ctx.Done()
			return time.Time{}, wire.ApplicationChange{}, ctx.Err()
		},
		InboxChanged: changed,
	}
	done := make(chan error, 1)
	go func() { done <- Maintain(ctx, directory, open, "example-integration", "source-1", nil, nil, policy) }()
	waitOpen := func() string {
		t.Helper()
		select {
		case instance := <-opens:
			return instance
		case err := <-done:
			t.Fatal("the presence ended", err)
		case <-ctx.Done():
			t.Fatal("no inbox open")
		}
		return ""
	}
	waitOpen()
	changed <- struct{}{}
	if instance := waitOpen(); instance != "instance-1" {
		t.Fatalf("the inbox opened again as %q", instance)
	}
	if n := directory.announces.Load(); n != 1 {
		t.Fatalf("%d announces; a title change announces nothing new", n)
	}
	cancel()
	<-done
}
