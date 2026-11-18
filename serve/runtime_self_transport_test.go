package main

import (
	"path/filepath"
	"runtime"
	"testing"

	identity "github.com/openabstractions/abstraction-identity"
)

// TestRuntimeSelfTransportExpectsTheProvedSpelling checks that the runtime
// reaches its own services expecting its program in the spelling the peer
// proof reports: /var, /tmp and /etc take their /private form on macOS, and
// every other spelling stays as written.
func TestRuntimeSelfTransportExpectsTheProvedSpelling(t *testing.T) {
	for _, c := range []struct{ path, darwin string }{
		{"/var/folders/ab/T/serve.test", "/private/var/folders/ab/T/serve.test"},
		{"/tmp/oa/openabstractions", "/private/tmp/oa/openabstractions"},
		{"/Users/a/.local/bin/openabstractions", "/Users/a/.local/bin/openabstractions"},
		{"/usr/local/bin/openabstractions", "/usr/local/bin/openabstractions"},
	} {
		want := c.path
		if runtime.GOOS == "darwin" {
			want = c.darwin
		}
		if got := identity.CanonicalProgramPath(c.path); got != want {
			t.Errorf("%s: spelled %s, want %s", c.path, got, want)
		}
	}
	transport, err := runtimeSelfTransport("fixture-endpoint")
	if err != nil {
		t.Fatal(err)
	}
	program := testProgram(t)
	want := identity.CanonicalProgramPath(filepath.Clean(program))
	if transport.Server == nil || transport.Server.Program != want || transport.Endpoint != "fixture-endpoint" {
		t.Fatalf("self transport %+v, want server program %s", transport, want)
	}
}
