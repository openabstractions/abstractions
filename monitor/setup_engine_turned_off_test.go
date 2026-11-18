package main

import (
	"context"
	"os/exec"
	"testing"
)

// TestSetupEngineTurnedOffRow runs setup_engine_turned_off_page_test.js
// against the served Setup page script.
func TestSetupEngineTurnedOffRow(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is required for the Panel receiver")
	}
	ctx, cancel := context.WithTimeout(context.Background(), testWait(t))
	defer cancel()
	if output, err := exec.CommandContext(ctx, node, "setup_engine_turned_off_page_test.js").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, output)
	}
}
