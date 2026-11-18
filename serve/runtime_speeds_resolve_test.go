package main

import (
	"testing"

	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-inference/go/abstraction/inference/speeds"
)

// The Panel resolves speeds@1 through the runtime's registry and reads a page
// of the measured speeds from the runtime it started.
func TestTheRuntimeResolvesAndServesModelSpeeds(t *testing.T) {
	options, _ := isolatedRuntime(t)
	startInferenceRuntime(t, options)
	binding, err := fixtureMachine(t, options.endpoint).ResolveService(t.Context(), "abstraction.inference/speeds@1", client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		t.Fatalf("resolve speeds@1: %v", err)
	}
	page, err := speeds.NewSpeedsClient(binding.Transport().WithContext(t.Context())).List("", 1)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if page.Outcome != speeds.SpeedListOutcomeListed {
		t.Fatalf("List answered %s: %s", page.Outcome, page.Reason)
	}
}
