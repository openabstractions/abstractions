package agentconn

import (
	"context"
	"testing"
)

// An unsigned preview helper gets the Mod's parked background watch, so an
// idle chat writes no renewal rows into Claude's ledger (2026-12-05).
func TestClaudeCurrentHelperParksOnAnUnsignedImage(t *testing.T) {
	program := ownImagePath()
	if program == "" {
		t.Fatal("the test binary's own image is unknown")
	}
	if agentImageSigned(program) {
		t.Skip("this test binary is signed")
	}
	if !claudeCurrentHelper(context.Background(), program) {
		t.Fatal("an unsigned helper on its own unmoved image was refused the parked background watch")
	}
	if claudeCurrentHelper(context.Background(), program+".missing") {
		t.Fatal("a helper whose program file is missing was given the parked background watch")
	}
}
