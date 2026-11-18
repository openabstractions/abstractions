package main

import (
	"context"
	"strings"
	"testing"
)

// A model with no host behind a published host view is refused at once. A
// host view withdrawn for a registry read under way holds the call until it
// is published again or the caller's time ends; a view that never comes
// back ends the wait with the caller's time and says why.
func TestARouteWaitsOnlyForAWithdrawnHostView(t *testing.T) {
	b := &runtimeHostBindings{}
	b.current.Store(&hostBindingPublication{view: hostBindingView{}})
	p := &runtimeProviders{hostBindings: b}
	if waited, err := p.awaitProjection(t.Context()); waited || err != nil {
		t.Fatalf("a settled view held the call: waited %v, %v", waited, err)
	}

	b.current.Store(&hostBindingPublication{pending: 1, reason: "source changed during registry read"})
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	waited, err := p.awaitProjection(ended)
	if !waited || err == nil || !strings.Contains(err.Error(), "source changed during registry read") {
		t.Fatalf("a withdrawn view at the end of the caller's time: waited %v, %v", waited, err)
	}
}
