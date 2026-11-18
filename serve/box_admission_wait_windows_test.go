//go:build windows

package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	cas "github.com/openabstractions/abstraction-cas/go"
	"github.com/openabstractions/abstraction-provider-kit/go/box"
	"github.com/openabstractions/abstraction-provider-kit/go/sandbox"
)

// TestABoxStartRunsWhenItsRuntimeStopsOrItsBudgetEnds runs the real 'run'
// path while a runtime holds the state's instance claim and never takes the
// box root's admission lock. When that runtime stops, the start wakes and the
// program runs at once. When it keeps running, the start waits out its budget
// and the program runs with the advisory line (KIT-B7).
func TestABoxStartRunsWhenItsRuntimeStopsOrItsBudgetEnds(t *testing.T) {
	for _, stage := range []string{"runtime stops", "budget ends"} {
		t.Run(stage, func(t *testing.T) {
			base := t.TempDir()
			state, workspace := filepath.Join(base, "state"), filepath.Join(base, "ws")
			for _, dir := range []string{state, workspace} {
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			b, err := box.Locate(filepath.Join(state, "boxes"), "box-wait", workspace)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := sandbox.DeleteProfile(b.Profile); err != nil {
					t.Error(err)
				}
			})
			unlock, err := cas.LockContext(context.Background(), filepath.Join(state, runtimeClaimName), false)
			if err != nil {
				t.Fatal(err)
			}
			defer unlock()
			saved := boxAdmissionBudget
			t.Cleanup(func() { boxAdmissionBudget = saved })
			boxAdmissionBudget = time.Minute
			if stage == "runtime stops" {
				go func() {
					time.Sleep(runtimeStopsAfter)
					unlock()
				}()
			} else {
				boxAdmissionBudget = 500 * time.Millisecond
			}
			cmd := filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe")
			var out, diag bytes.Buffer
			began := time.Now()
			if err := runCommand([]string{"box-wait", workspace, "--program", cmd, "--state-dir", state, "--", "/c", "echo boxed> made.txt & exit /b 0"}, &out, &diag); err != nil {
				t.Fatalf("run: %v\n%s", err, diag.String())
			}
			took := time.Since(began)
			if data, err := os.ReadFile(filepath.Join(workspace, "made.txt")); err != nil || !strings.HasPrefix(string(data), "boxed") {
				t.Fatalf("the program did not run: %q %v\n%s", data, err, diag.String())
			}
			advised := strings.Contains(diag.String(), "may not answer")
			switch stage {
			case "runtime stops":
				if advised || took > 30*time.Second {
					t.Fatalf("the start did not wake when the runtime stopped: %s\n%s", took, diag.String())
				}
			case "budget ends":
				if !advised || took < boxAdmissionBudget {
					t.Fatalf("the start did not wait out its budget and advise: %s\n%s", took, diag.String())
				}
			}
		})
	}
}

// runtimeStopsAfter lets the box start reach its wait on the runtime claim
// before the runtime stops. It is the case's input, not a limit.
const runtimeStopsAfter = 500 * time.Millisecond
