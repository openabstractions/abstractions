//go:build paneldev

package main

import (
	"os"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-facade/go-core/bootstrap"
)

// A developer Panel never talks to the installed runtime by itself; a runtime
// its caller names stays the caller's choice.
func TestDeveloperPanelReachesOnlyANamedRuntime(t *testing.T) {
	t.Setenv(bootstrap.RuntimeEndpointVariable, "")
	developerRuntime()
	if got := os.Getenv(bootstrap.RuntimeEndpointVariable); !strings.Contains(got, "paneldev-") {
		t.Fatalf("a developer Panel without a named runtime uses %q", got)
	}
	t.Setenv(bootstrap.RuntimeEndpointVariable, "named")
	developerRuntime()
	if got := os.Getenv(bootstrap.RuntimeEndpointVariable); got != "named" {
		t.Fatalf("the named runtime became %q", got)
	}
}
