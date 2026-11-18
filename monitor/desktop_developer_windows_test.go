//go:build windows && paneldev

package main

import (
	"errors"
	"net"
	"os"
	"testing"
)

// The developer HTTP Panel reports a closed standard output.
func TestDeveloperPanelClosedStdoutKeepsWriteFailure(t *testing.T) {
	previousStdout, listen := os.Stdout, panelListen
	defer func() { os.Stdout, panelListen = previousStdout, listen }()
	closed, err := os.CreateTemp(t.TempDir(), "closed-stdout")
	if err != nil {
		t.Fatal(err)
	}
	if err := closed.Close(); err != nil {
		t.Fatal(err)
	}
	os.Stdout = closed
	var bound net.Listener
	panelListen = func(network, address string) (net.Listener, error) {
		var err error
		bound, err = listen(network, address)
		return bound, err
	}
	defer func() {
		if bound != nil {
			bound.Close()
		}
	}()
	if err := runServicePanel("127.0.0.1:0", false, false, "setup", false, applicationStart{}); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("developer HTTP swallowed stdout failure: %v", err)
	}
}
