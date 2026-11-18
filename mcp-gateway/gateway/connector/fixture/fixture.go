// Package fixture composes the gateway's test runtime: the published
// oatest runtime (abstraction-facade/go/oatest) and the gateway's native
// fixture program. Nothing here reaches an installed runtime.
package fixture

import (
	"context"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/oatest"
)

// Secret is the credential the router sends upstream (oatest.Secret).
const Secret = oatest.Secret

// Config names the runtime's endpoints and its admitted programs (oatest.Config).
type Config = oatest.Config

// Runtime is a started runtime (oatest.Runtime).
type Runtime = oatest.Runtime

// Endpoint names a private local endpoint (oatest.Endpoint).
func Endpoint(name string) string { return oatest.Endpoint(name) }

// NewConfig gives every endpoint of a Config a fresh private name (oatest.NewConfig).
func NewConfig(name string) Config { return oatest.NewConfig(name) }

// Program is the canonical form of a program path (oatest.Program).
func Program(path string) string { return oatest.Program(path) }

// Start serves the runtime until Stop (oatest.Start).
func Start(t testing.TB, cfg Config) *Runtime {
	t.Helper()
	return oatest.Start(t, cfg)
}

// TestContext bounds a fixture call by the invoking test (oatest.TestContext).
func TestContext(t testing.TB) (context.Context, context.CancelFunc) {
	t.Helper()
	return oatest.TestContext(t)
}

// BuildGateway builds the gateway's native fixture program
// (mcp-gateway/gateway/internal/nativefixture) into dir as name plus the platform's
// executable suffix, and returns its path. Each distinct path is a distinct
// native Program principal.
func BuildGateway(t testing.TB, dir, name string) string {
	t.Helper()
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate the fixture source")
	}
	module := filepath.Join(filepath.Dir(filepath.Dir(thisFile)), "gateway")
	suffix, err := exec.Command("go", "env", "GOEXE").Output()
	if err != nil {
		t.Fatalf("go env GOEXE: %v", err)
	}
	path := filepath.Join(dir, name+strings.TrimSpace(string(suffix)))
	cmd := exec.Command("go", "build", "-C", module, "-buildvcs=false", "-o", path, "./internal/nativefixture")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build gateway fixture: %v\n%s", err, out)
	}
	return path
}
