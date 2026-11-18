package main

import (
	"slices"
	"testing"

	host "github.com/openabstractions/abstraction-facade/go/runtime"
)

// An isolated runtime hands the application instances it starts its own
// endpoint, and never one its parent carried or another runtime in the same
// process set.
func TestOwnedApplicationGetsItsRuntimesEndpoint(t *testing.T) {
	t.Setenv(runtimeEndpointVar, `\\.\pipe\parent-runtime`)
	own := `\\.\pipe\oa-isolated-x`
	set := applicationEnvironment(runtimeFlags{endpoint: own, isolated: "x"}, host.Options{Endpoint: own})
	other := `\\.\pipe\oa-isolated-y`
	otherSet := applicationEnvironment(runtimeFlags{endpoint: other, isolated: "y"}, host.Options{Endpoint: other})
	var mine, theirs applicationDirectory
	mine.ownedApplicationSet.Store(&set)
	theirs.ownedApplicationSet.Store(&otherSet)
	env := mine.ownedApplicationEnvironment()
	if !slices.Contains(env, runtimeEndpointVar+"="+own) || slices.Contains(env, runtimeEndpointVar+`=\\.\pipe\parent-runtime`) || slices.Contains(env, runtimeEndpointVar+"="+other) {
		t.Fatalf("instance environment lacks the runtime's own endpoint: %v", env)
	}
	if got := applicationEnvironment(runtimeFlags{}, host.Options{Endpoint: own}); got != nil {
		t.Fatalf("the installed runtime names itself to instances: %v", got)
	}
}
