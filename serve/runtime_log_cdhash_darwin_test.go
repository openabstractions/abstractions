//go:build darwin && cgo

package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	identity "github.com/openabstractions/abstraction-identity"
)

const runtimeCDHashCLIEnv = "OA_TEST_RUNTIME_CDHASH_CLI"

// The runtime started through the real start serves its own log rows to a
// CLI of its own ad hoc signed image over XPC: the peer's cdhash equals the
// runtime's own and the peer runs from the runtime's program. A copy of the
// same build re-signed ad hoc under another identifier carries another
// cdhash and gets the refusal for runtime rows.
func TestRuntimeLogAdmitsTheRuntimesOwnAdHocImage(t *testing.T) {
	if _, err := identity.SelfCDHash(); err != nil {
		t.Fatalf("the test binary's own code proves no program: %v", err)
	}
	options, _ := isolatedRuntime(t)
	if !strings.HasPrefix(options.endpoint, "xpc:") {
		t.Skip("needs the isolated XPC namespace of the oa_xpctest build")
	}
	startGroupRuntime(t, options)
	program := testProgram(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	cli := func(image string) string {
		t.Helper()
		cmd := exec.CommandContext(ctx, image, "-test.run=^TestRuntimeCDHashCLI$")
		cmd.Env = append(os.Environ(), runtimeCDHashCLIEnv+"="+options.endpoint+"\n"+program)
		out, _ := cmd.CombinedOutput()
		return string(out)
	}
	own := cli(program)
	if !strings.Contains(own, "RUNTIME-ROWS yes") {
		t.Fatalf("the runtime's own image read no runtime rows:\n%s", own)
	}

	other := filepath.Join(t.TempDir(), filepath.Base(program))
	raw, err := os.ReadFile(program)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(other, raw, 0o700); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.CommandContext(ctx, "/usr/bin/codesign", "--force", "--sign", "-", "--options", "runtime,library",
		"--identifier", "org.openabstractions.test.another", other).CombinedOutput(); err != nil {
		t.Fatalf("codesign: %v\n%s", err, out)
	}
	if got := cli(other); !strings.Contains(got, "RUNTIME-ROWS no") {
		t.Fatalf("another image read runtime rows:\n%s", got)
	}
}

// TestRuntimeCDHashCLI is the CLI of TestRuntimeLogAdmitsTheRuntimesOwnAdHocImage:
// `logs --json` against the runtime, reporting whether rows of the runtime's
// program came back.
func TestRuntimeCDHashCLI(t *testing.T) {
	value := os.Getenv(runtimeCDHashCLIEnv)
	if value == "" {
		t.Skip("runs as the CLI of TestRuntimeLogAdmitsTheRuntimesOwnAdHocImage")
	}
	endpoint, program, _ := strings.Cut(value, "\n")
	var out, diagnostics bytes.Buffer
	err := logsCommand([]string{"--endpoint", endpoint, "--runtime-program", program, "--json"}, &out, &diagnostics)
	rows := err == nil && strings.Contains(out.String(), identity.CanonicalProgramPath(program))
	t.Logf("logs: err %v\nout %s\ndiagnostics %s", err, out.String(), diagnostics.String())
	if rows {
		t.Log("RUNTIME-ROWS yes")
	} else {
		t.Log("RUNTIME-ROWS no")
	}
}
