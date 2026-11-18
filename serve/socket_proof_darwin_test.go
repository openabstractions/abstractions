package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
)

// An AF_UNIX caller on macOS is proven to pid at most, and a server that
// needs a program refuses it; rights-checked calls on macOS go
// over XPC.
func TestMacSocketCallerIsRefusedAsAProgram(t *testing.T) {
	dir, err := os.MkdirTemp("/private/tmp", "oa-sp-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	endpoint := filepath.Join(dir, "s")
	listener, err := listen.Listen(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			done <- err
			return
		}
		defer conn.Close()
		call, err := listen.ReceiveFramed(ctx, conn, listen.Program, 1024)
		if call != nil {
			call.Close()
		}
		done <- err
	}()
	_ = (listen.FrameClient{Endpoint: endpoint, Timeout: time.Minute}).WriteFrameContext(ctx, []byte("proof probe"))
	if err := <-done; !errors.Is(err, identity.ErrNotProven) {
		t.Fatalf("a socket caller on macOS answered %v, want the pid refusal", err)
	}
}
