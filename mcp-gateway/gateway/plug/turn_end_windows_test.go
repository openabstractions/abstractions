package plug

import (
	"context"
	"errors"
	"io"
	"os"
	"strconv"
	"testing"
)

// turnOutputLines is how many lines TestTurnOutputChild writes.
const turnOutputLines = 200_000

// TestSucceededReadsTheWholeOutputWithoutACopy: Succeeded reads the turn's
// output as it is written, every byte of it, through a stream the plug
// copies nowhere; the turn's end carries its answer. A program that exits
// with another code ended by exit, whatever Succeeded answers.
func TestSucceededReadsTheWholeOutputWithoutACopy(t *testing.T) {
	program := copyOfThisTest(t)
	run := func(exit string, answer error) (int64, TurnEnd) {
		t.Helper()
		var read int64
		ended := make(chan TurnEnd, 1)
		command := Command{Program: program, Args: []string{"-test.run=^TestTurnOutputChild$"}, Env: []string{"OA_TEST_TURN_OUTPUT=" + exit}}
		succeeded := func(_ context.Context, output io.Reader) error {
			if _, ok := output.(*turnOutput); !ok {
				t.Errorf("Succeeded got %T, want the stream itself", output)
			}
			n, err := io.Copy(io.Discard, output)
			read = n
			if err != nil {
				return err
			}
			return answer
		}
		if err := startTurnThen(t.Context(), command, succeeded, "", func(e TurnEnd) { ended <- e }); err != nil {
			t.Fatal(err)
		}
		select {
		case e := <-ended:
			return read, e
		case <-t.Context().Done():
			t.Fatal("the turn did not end")
		}
		return 0, 0
	}
	line := int64(len("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef\n"))
	if n, end := run("0", nil); end != TurnSucceeded || n < turnOutputLines*line {
		t.Fatalf("a good turn: %d bytes read, end %q", n, end)
	}
	if _, end := run("0", errors.New("is_error")); end != TurnEndedResult {
		t.Fatalf("a turn whose result is no success: %q", end)
	}
	if _, end := run("4", nil); end != TurnEndedExit {
		t.Fatalf("a turn that exited 4: %q", end)
	}
}

// TestTurnOutputChild is a turn's program: it writes turnOutputLines lines
// and exits with OA_TEST_TURN_OUTPUT's code.
func TestTurnOutputChild(t *testing.T) {
	code := os.Getenv("OA_TEST_TURN_OUTPUT")
	if code == "" {
		t.Skip("runs as a turn's program")
	}
	for range turnOutputLines {
		_, _ = os.Stdout.WriteString("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef\n")
	}
	n, _ := strconv.Atoi(code)
	os.Exit(n)
}
