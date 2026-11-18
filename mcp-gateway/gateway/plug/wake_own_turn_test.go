package plug

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
)

const (
	heldTurnVariable = "OA_PLUG_TEST_HELD_TURN"
	heldTurnParent   = "OA_PLUG_TEST_HELD_TURN_PARENT"
)

// TestPlugHeldTurnProgram is the woken turn's program in
// TestWakeWaitsForATurnItStarted: it runs until its folder holds "release",
// the test has removed that folder, or the test process that started it has
// ended. A program left running would hold the test binary go removes.
func TestPlugHeldTurnProgram(t *testing.T) {
	dir := os.Getenv(heldTurnVariable)
	if dir == "" {
		t.Skip("runs as a woken turn's program only")
	}
	parent, _ := strconv.Atoi(os.Getenv(heldTurnParent))
	for range 60000 {
		if _, err := os.Stat(filepath.Join(dir, "release")); err == nil || !processAlive(parent) {
			return
		}
		if _, err := os.Stat(dir); os.IsNotExist(err) {
			return
		}
		time.Sleep(turnPoll)
	}
}

// processAlive reports whether the process pid still runs.
func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	defer p.Release()
	if runtime.GOOS == "windows" {
		return true
	}
	return p.Signal(syscall.Signal(0)) == nil
}

// heldTurnHost starts the held turn program and counts its TurnCommand calls.
type heldTurnHost struct {
	outcomeHost
	dir   string
	turns int
	// handsOver makes each turn one the program takes over.
	handsOver bool
	// answers makes each turn the answering stand-in that leaves a running
	// child on its output.
	answers bool
}

// TurnSucceeded reads the answering stand-in's result; other turns hand
// over or have no result to read.
func (h *heldTurnHost) TurnSucceeded(ctx context.Context, output io.Reader) error {
	if !h.answers {
		_, err := io.Copy(io.Discard, output)
		return err
	}
	return answeringResult(0)(ctx, output)
}

func (h *heldTurnHost) TurnCommand(context.Context, Turn) (Command, error) {
	h.turns++
	self, err := os.Executable()
	if h.answers {
		return Command{Program: self, Args: []string{"-test.run=^TestPlugAnsweringTurnProgram$"},
			Env: []string{heldTurnVariable + "=" + h.dir, heldTurnParent + "=" + strconv.Itoa(os.Getpid()), answeringTurnVariable + "=child"}}, err
	}
	return Command{Program: self, Args: []string{"-test.run=^TestPlugHeldTurnProgram$"},
		Env: []string{heldTurnVariable + "=" + h.dir, heldTurnParent + "=" + strconv.Itoa(os.Getpid())}, HandsOver: h.handsOver}, err
}

// A wake while a turn this instance started still runs answers busy before
// the agent program shows as open, and starts no second turn. Once that turn
// has ended, the next wake starts a turn.
func TestWakeWaitsForATurnItStarted(t *testing.T) {
	panel := registration.PanelManifest{Name: "agent",
		AgentHost: &registration.AgentHost{Tested: &registration.TestedVersions{Lowest: "1.0", Highest: "1.9"}},
		Wake:      &registration.AgentWake{LimitsHostTools: true}}
	host := &heldTurnHost{outcomeHost: outcomeHost{version: "1.2"}, dir: t.TempDir()}
	i := &plugInstance{host: host, instance: "inst-1", policy: panelWakePolicy(panel), application: testApplication, state: t.TempDir()}
	// Every path releases the held turns, also a failing one.
	t.Cleanup(func() { _ = os.WriteFile(filepath.Join(host.dir, "release"), nil, 0o600) })
	wake := func(pointer string) applications.HostActivationResult {
		arguments, _ := json.Marshal(map[string]any{"context": "ctx", "pointer": pointer, "chat": map[string]any{"chat_id": "chat-1"}, "limit_host_tools": true})
		raw, _ := i.call(t.Context(), wakeVerb, arguments)
		got, err := applications.DecodeHostActivationResult(raw)
		if err != nil {
			t.Fatal(err)
		}
		return *got
	}
	if got := wake("p1"); got.Outcome != applications.HostActivationOutcomeApplied {
		t.Fatalf("the first wake: %+v", got)
	}
	if got := wake("p2"); got.Outcome != applications.HostActivationOutcomeUnavailable || got.Reason != "unavailable:busy" || host.turns != 1 {
		t.Fatalf("a wake while the started turn runs: %+v after %d turn commands", got, host.turns)
	}
	if err := os.WriteFile(filepath.Join(host.dir, "release"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for {
		i.turnMu.Lock()
		running := i.turns
		i.turnMu.Unlock()
		if running == 0 {
			break
		}
		select {
		case <-t.Context().Done():
			t.Fatal("the released turn did not end")
		case <-time.After(turnPoll):
		}
	}
	if got := wake("p3"); got.Outcome != applications.HostActivationOutcomeApplied || host.turns != 2 {
		t.Fatalf("a wake after the turn ended: %+v after %d turn commands", got, host.turns)
	}
}

// turnPoll is the reread period of the turn count, never a limit: the
// test's own context ends the wait.
const turnPoll = 10 * time.Millisecond
