//go:build windows

package main

import (
	"context"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/bootstrap"
	"github.com/openabstractions/abstraction-identity/listen"
)

// FRAME-CALLER-DEADLINE: the host supervisor finds a runtime that holds the
// endpoint present however late it would answer. A listener that never
// accepts a call is present; an endpoint no listener holds is absent. The
// check sends no request, so a busy runtime is never taken for absent and
// joined by a second child.
func TestRuntimeServedIsTheEndpointsListenerNotItsAnswerTime(t *testing.T) {
	id, err := applicationToken()
	if err != nil {
		t.Fatal(err)
	}
	endpoint := mustProviderEndpoint(t, "oa-test-runtime-served-"+id[:16])
	t.Setenv(bootstrap.RuntimeEndpointVariable, endpoint)
	if runtimeServed(context.Background()) {
		t.Fatal("an endpoint no listener holds reads served")
	}
	listener, err := listen.ListenFramed(endpoint, listen.Program)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	// Nothing accepts or answers on this listener: it is a runtime too busy
	// to answer within any probe.
	if !runtimeServed(context.Background()) {
		t.Fatal("an endpoint a silent listener holds reads absent")
	}
}
