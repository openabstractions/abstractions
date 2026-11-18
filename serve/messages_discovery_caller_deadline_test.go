package main

import (
	"context"
	"testing"
	"time"
)

// A discovery refresh carries no fixed bound of its own: it runs on the
// runtime's lifetime, a caller with a long deadline waits until the refresh
// ends, a cancelled caller ends only its own wait, and the runtime's end
// ends the refresh.
func TestDiscoveryRefreshFollowsCallerAndLifetime(t *testing.T) {
	lifetime, end := context.WithCancel(t.Context())
	defer end()
	entered, gate := make(chan context.Context, 2), make(chan struct{})
	m := newMessageDiscovery(lifetime, func(ctx context.Context, application string) ([]applicationAttachSession, error) {
		entered <- ctx
		open := gate
		if application != "a" {
			open = nil // only the runtime's end ends this refresh
		}
		select {
		case <-open:
			return []applicationAttachSession{{Context: "chat-" + application, Updated: 1}}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}, nil)

	// A cancelled caller ends its wait while the refresh keeps running.
	cancelled, cancel := context.WithCancel(t.Context())
	answered := make(chan []applicationAttachSession, 1)
	go func() { answered <- m.sessions(cancelled, "a", false) }()
	refresh := <-entered
	if deadline, ok := refresh.Deadline(); ok {
		t.Fatal("the refresh carries a fixed deadline", time.Until(deadline))
	}
	cancel()
	if got := <-answered; len(got) != 0 {
		t.Fatal("a cancelled caller read a snapshot", got)
	}
	if refresh.Err() != nil {
		t.Fatal("a cancelled caller ended the shared refresh")
	}

	// A caller with a long deadline waits for the same refresh to end.
	caller, stop := context.WithTimeout(t.Context(), time.Hour) // product wait: a caller deadline longer than any former fixed bound
	defer stop()
	go func() { answered <- m.sessions(caller, "a", false) }()
	close(gate)
	if got := <-answered; len(got) != 1 || got[0].Context != "chat-a" {
		t.Fatal("the long-deadline caller did not receive the refresh", got)
	}

	// The runtime's end ends a refresh in flight.
	go func() { answered <- m.sessions(t.Context(), "b", false) }()
	second := <-entered
	end()
	<-second.Done()
	if got := <-answered; len(got) != 0 {
		t.Fatal("an ended refresh produced a snapshot", got)
	}
}
