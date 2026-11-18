package main

import (
	"bytes"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/client"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/go/privatedir"
	"github.com/openabstractions/abstraction-identity/listen"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/plug/plugtest"
)

// pairedRuntimeVariable names the published 0.9.0 openabstractions.exe.
const pairedRuntimeVariable = "OA_PAIRED_RUNTIME_0_9_0"

// A state folder written by this runtime, with a Turn on, an install mark
// and a removal, is copied to a temporary folder. The published 0.9.0
// runtime starts on the copy with no window, and its applications service
// answers.
func TestNinetyOneStateStartsNinetyZero(t *testing.T) {
	published := os.Getenv(pairedRuntimeVariable)
	if published == "" {
		t.Skip("SKIPPED, NOT PASSED: " + pairedRuntimeVariable + " names no published 0.9.0 runtime. This test must run once with it before the merge.")
	}
	run := agent1478Fixture(t)
	agent1478Register(t, run, "agent", run.f.answerer.Program)
	if got := run.d.enrollByTurnOn(run.ctx, run.f.panel, "agent", "", placeTurnOn{}, func() error { return nil }); got.Enrollment == nil || got.Enrollment.State != applications.AgentEnrollmentStateEnrolled {
		t.Fatalf("turn on: %+v", got)
	}
	installed := installMark(run)
	agent := *installed.Agent
	agent.Basis, agent.TurnedOnBy, agent.TurnedOnRevision, agent.Install = agentBasisInstall, "", "", "A"
	installed.Agent = &agent
	if err := run.d.setConnectionMark(run.ctx, "installed", &installed, nil); err != nil {
		t.Fatal(err)
	}
	if run.d.v3 != nil {
		if err := run.d.v3.recordRemoval(run.ctx, applicationRemoval{Application: "gone", Title: "Gone", RemovedAt: time.Now().UTC()}); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile(filepath.Join(run.d.dir, selfRegisteredFile))
	if err == nil {
		ninetyZeroAccepts(t, raw)
	}
	// 0.9.0 refuses a state folder another account can write, and a
	// temporary folder inherits the entries of its parent.
	copied := filepath.Join(t.TempDir(), "state")
	if err := privatedir.Make(copied); err != nil {
		t.Fatal(err)
	}
	copyFolder(t, run.state, copied)

	var stderr bytes.Buffer
	cmd, endpoint, err := plugtest.StartRuntime(t.Context(), plugtest.RuntimeStart{
		Program: published, Isolated: fmt.Sprintf("ninety-zero-%d-%d", os.Getpid(), ninetyZeroStarts.Add(1)), StateDir: copied,
		Operator: executableForTest(t), Stderr: &stderr,
		Prepare: func(c *exec.Cmd) {
			c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000} // CREATE_NO_WINDOW
		},
	})
	if err != nil {
		t.Fatalf("0.9.0 did not start on the copied state: %v\n%s", err, stderr.String())
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	})
	who, err := identity.Self()
	if err != nil {
		t.Fatal(err)
	}
	machine := client.NewVerified(endpoint, listen.ServerExpectation{Principal: who, Program: identity.CanonicalProgramPath(filepath.Clean(published))})
	if _, err := machine.ResolveService(t.Context(), "abstraction.facade/applications@3", local); err != nil {
		t.Fatalf("0.9.0's applications service: %v\n%s", err, stderr.String())
	}
	if strings.Contains(stderr.String(), "invalid self") {
		t.Fatalf("0.9.0 refused the marks:\n%s", stderr.String())
	}
	// 0.9.0 reads only self-registered.json (currentAgentEnrollment at
	// 5cb45882b3). An app with no mark there reads state none, "not
	// connected", and enrolls only through its question. The app turned on
	// here must have no enrolled mark there, so 0.9.0 never connects it.
	after, err := os.ReadFile(filepath.Join(copied, "applications", selfRegisteredFile))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if after != nil {
		marks := map[string]selfMark{}
		if err := decodeApplicationSelfMarks(after, &marks); err != nil {
			t.Fatal(err)
		}
		if m := marks["agent"]; m.Agent != nil && m.Agent.State == "enrolled" {
			t.Fatalf("0.9.0 reads the app turned on in 0.9.1 as enrolled: %+v", m.Agent)
		}
	}
}

// ninetyZeroStarts numbers this process's starts, so each has an isolated
// name of its own beside a parallel run of the same test.
var ninetyZeroStarts atomic.Int64

func executableForTest(t *testing.T) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return self
}

// copyFolder copies the regular files under from to to.
func copyFolder(t *testing.T, from, to string) {
	t.Helper()
	err := filepath.WalkDir(from, func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(from, path)
		if err != nil {
			return err
		}
		target := filepath.Join(to, rel)
		if e.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		if !e.Type().IsRegular() {
			return nil
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, in); err != nil {
			out.Close()
			return err
		}
		return out.Close()
	})
	if err != nil {
		t.Fatal(err)
	}
}
