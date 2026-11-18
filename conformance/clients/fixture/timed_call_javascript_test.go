package fixture

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-identity/listen"
)

// Match the native C fixture's budget. A repeat spends at least its first
// session's full first-request window before the newer frame is produced.
const timedJavaScriptBudgetMS = 5000

func TestNativeJavaScriptTimedCallThroughTypedGo(t *testing.T) {
	kind := os.Getenv("OA_NATIVE_TIMED_JS_KIND")
	if kind == "" {
		t.Skip("set OA_NATIVE_TIMED_JS_KIND to node or bun to require the native fixture")
	}
	if kind != "node" && kind != "bun" {
		t.Fatal("OA_NATIVE_TIMED_JS_KIND must be node or bun")
	}
	program := timedJavaScriptFile(t, "OA_NATIVE_TIMED_JS_PROGRAM")
	native := timedJavaScriptFile(t, "OA_NATIVE_TIMED_JS_BINDING")
	script, err := filepath.Abs("timed_call.mjs")
	if err != nil {
		t.Fatal(err)
	}
	_, plain := timedCallRequest(t)
	for _, mode := range []struct {
		name       string
		sessions   bool
		capability uint32
		maxFrame   int
		timed      bool
		repeat     bool
	}{
		{"bit-zero", true, listen.CapabilityTimeout, 4096, true, false},
		{"no-bit", true, 0, 4096, false, false},
		{"single", false, 0, 4096, false, false},
		{"timed-overflow", true, listen.CapabilityTimeout, len(plain), false, false},
		{"closing-repeat", true, listen.CapabilityTimeout, 4096, true, true},
	} {
		t.Run(mode.name, func(t *testing.T) {
			fixture := startTimedCallFixture(t, mode.sessions, mode.capability, mode.repeat)
			cmd := exec.CommandContext(fixture.ctx, program, script, kind, native, fixture.endpoint,
				strconv.FormatBool(mode.sessions), strconv.Itoa(mode.maxFrame), strconv.Itoa(timedJavaScriptBudgetMS))
			cmd.Dir = t.TempDir()
			cmd.Env = append(cmd.Environ(), "NODE_OPTIONS=", "NODE_PATH=", "BUN_OPTIONS=")
			report, err := Output(fixture.ctx, cmd)
			if err != nil {
				t.Fatalf("%s native consumer: %v\n%s", kind, err, report)
			}
			var receipt struct {
				Runtime string `json:"runtime"`
				Version string `json:"version"`
			}
			if err := json.Unmarshal(report, &receipt); err != nil || receipt.Runtime != kind || receipt.Version == "" {
				t.Fatalf("invalid %s runtime receipt %q: %v", kind, report, err)
			}
			seen := fixture.observe(t)
			if seen.err != nil || seen.limited != mode.timed || seen.dispatched != 1 {
				t.Fatalf("typed Go dispatches %d, deadline limited %v, error %v", seen.dispatched, seen.limited, seen.err)
			}
			var envelope struct {
				TimeoutMS *int64 `json:"timeout_ms"`
			}
			if err := json.Unmarshal(seen.frame, &envelope); err != nil || (envelope.TimeoutMS != nil) != mode.timed {
				t.Fatalf("unexpected timeout_ms in %q: %v", seen.frame, err)
			}
			want := plain
			if envelope.TimeoutMS != nil {
				limit := int64(timedJavaScriptBudgetMS)
				if mode.repeat {
					limit -= timedFixtureFirstRequest.Milliseconds()
				}
				if ms := *envelope.TimeoutMS; ms <= 0 || ms > limit {
					t.Fatalf("sent budget %d ms, want a remainder no greater than %d ms", ms, limit)
				}
				want, err = wire.RetimedFrame(plain, envelope.TimeoutMS)
				if err != nil {
					t.Fatal(err)
				}
			}
			if !bytes.Equal(seen.frame, want) {
				t.Fatalf("received %q, want generated frame %q", seen.frame, want)
			}
			var connections, markers int32 = 1, 0
			if mode.repeat {
				connections, markers = 2, 1
			}
			if got, n := fixture.physical.connections.Load(), fixture.physical.markers.Load(); got != connections || n != markers {
				t.Fatalf("physical connections/closing markers = %d/%d, want %d/%d", got, n, connections, markers)
			}
			t.Logf("%s", bytes.TrimSpace(report))
		})
	}
}

func timedJavaScriptFile(t *testing.T, name string) string {
	t.Helper()
	path := os.Getenv(name)
	if !filepath.IsAbs(path) {
		t.Fatalf("%s must name an absolute local file", name)
	}
	data, err := os.Stat(path)
	if err != nil || !data.Mode().IsRegular() {
		t.Fatalf("%s must name a regular local file: %v", name, err)
	}
	return path
}
