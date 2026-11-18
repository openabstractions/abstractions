package plug

import (
	"bufio"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestPlugAnswersInitializeWhileRegistrationWaits starts this test binary as
// a plug chat process through Main, with a runtime that never answers its
// registration and no runtime at the endpoint it serves. The host's
// initialize gets its answer before the test's own deadline.
func TestPlugAnswersInitializeWhileRegistrationWaits(t *testing.T) {
	if os.Getenv("OA_PLUG_REGISTER_WAITS") != "" {
		examples := filepath.Join("..", "..", "..", "examples", "agent-plug", "cmd", "oa-example-integration")
		application, err := os.ReadFile(filepath.Join(examples, "application-manifest.json"))
		if err != nil {
			t.Fatal(err)
		}
		panel, err := os.ReadFile(filepath.Join(examples, "panel-manifest.json"))
		if err != nil {
			t.Fatal(err)
		}
		registerPlug = func(ctx context.Context) error {
			<-ctx.Done()
			return ctx.Err()
		}
		os.Args = os.Args[:1]
		os.Exit(Main(&metaHost{}, application, panel))
	}
	ctx := t.Context()
	if deadline, ok := t.Deadline(); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline.Add(-time.Until(deadline)/20))
		defer cancel()
	}
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestPlugAnswersInitializeWhileRegistrationWaits$")
	cmd.Env = append(os.Environ(), "OA_PLUG_REGISTER_WAITS=1",
		`ABSTRACTION_RUNTIME_ENDPOINT=\\.\pipe\oa-absent-runtime-`+strings.ReplaceAll(t.Name(), "/", "-"))
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = in.Close(); _ = cmd.Wait() }()
	if _, err := in.Write([]byte(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"host","version":"1"}}}` + "\n")); err != nil {
		t.Fatal(err)
	}
	answered := make(chan string, 1)
	go func() {
		lines := bufio.NewScanner(out)
		lines.Buffer(make([]byte, 1<<20), 1<<20)
		for lines.Scan() {
			if strings.Contains(lines.Text(), `"id":1`) {
				answered <- lines.Text()
				return
			}
		}
		close(answered)
	}()
	select {
	case line, ok := <-answered:
		if !ok || !strings.Contains(line, `"result"`) {
			t.Fatalf("initialize answer = %q", line)
		}
	case <-ctx.Done():
		t.Fatal("the plug did not answer initialize while its registration waited")
	}
}

