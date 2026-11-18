package plug

import (
	"os"
	"testing"
)

// A program that hands over the turn and exits with an error started no turn.
func TestHandedOverTurnThatFailsIsNotStarted(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := startTurn(t.Context(), Command{Program: self, Args: []string{"-oa-no-such-flag"}, HandsOver: true}, nil, ""); err == nil {
		t.Fatal("a queue command that exited with an error counted as a started turn")
	}
	if err := startTurn(t.Context(), Command{Program: self, Args: []string{"-test.run=^$"}, HandsOver: true}, nil, ""); err != nil {
		t.Fatalf("a queue command that exited cleanly: %v", err)
	}
}
