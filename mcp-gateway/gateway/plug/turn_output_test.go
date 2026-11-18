package plug

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
)

const (
	answeringTurnVariable = "OA_PLUG_TEST_ANSWERING_TURN"
	bigResultBytes        = 6 << 20
)

// TestPlugAnsweringTurnProgram is a stand-in for an agent program's turn: it
// writes its JSON result and exits. With "child" it first starts the held
// turn program, which inherits its standard output and keeps running; with
// "big" the result carries bigResultBytes of padding.
func TestPlugAnsweringTurnProgram(t *testing.T) {
	mode := os.Getenv(answeringTurnVariable)
	if mode == "" {
		t.Skip("runs as a woken turn's program only")
	}
	result := map[string]any{"type": "result", "subtype": "success", "is_error": false}
	if mode == "big" {
		result["pad"] = strings.Repeat("x", bigResultBytes)
	}
	raw, _ := json.Marshal(result)
	_, _ = os.Stdout.Write(append(raw, '\n'))
	if mode == "child" {
		self, _ := os.Executable()
		child := exec.Command(self, "-test.run=^TestPlugHeldTurnProgram$")
		child.Stdout = os.Stdout
		if err := child.Start(); err != nil {
			os.Exit(3)
		}
	}
	os.Exit(0)
}

// answeringResult reads the stand-in's result: success with the padding it
// should carry.
func answeringResult(pad int) func(context.Context, io.Reader) error {
	return func(_ context.Context, output io.Reader) error {
		var result struct {
			Subtype string `json:"subtype"`
			Pad     string `json:"pad"`
		}
		if err := json.NewDecoder(output).Decode(&result); err != nil {
			return err
		}
		if result.Subtype != "success" || len(result.Pad) != pad {
			return errors.New("an incomplete result")
		}
		return nil
	}
}

// A turn whose program answered and exited ends at once, also while a
// program it started still holds its output: wake_end answers applied, and
// the next wake starts a turn instead of answering busy.
func TestTurnEndsWhenItsProgramExits(t *testing.T) {
	r := startWakeEndRun(t)
	host := r.host
	host.answers = true
	for _, pointer := range []string{"p1", "p2"} {
		if _, a := r.send(wakeVerb, wakeArguments("ctx", "chat-1", pointer)); r.result(a).Outcome != applications.HostActivationOutcomeApplied {
			t.Fatalf("the wake for %s did not start a turn", pointer)
		}
		_, a := r.send(wakeEndVerb, wakeArguments("ctx", "chat-1", pointer))
		if got := r.result(a); got.Outcome != applications.HostActivationOutcomeApplied {
			t.Fatalf("wake_end for %s: %+v", pointer, got)
		}
	}
	if host.turns != 2 {
		t.Fatalf("turns started: %d", host.turns)
	}
}

// A result of several megabytes that the program writes just before it
// exits is read whole.
func TestTurnReadsALargeResultWhole(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ended := make(chan TurnEnd, 1)
	command := Command{Program: self, Args: []string{"-test.run=^TestPlugAnsweringTurnProgram$"}, Env: []string{answeringTurnVariable + "=big"}}
	if err := startTurnThen(t.Context(), command, answeringResult(bigResultBytes), "", func(e TurnEnd) { ended <- e }); err != nil {
		t.Fatal(err)
	}
	select {
	case e := <-ended:
		if e != TurnSucceeded {
			t.Fatalf("the turn ended %q", e)
		}
	case <-t.Context().Done():
		t.Fatal("the turn did not end")
	}
}
