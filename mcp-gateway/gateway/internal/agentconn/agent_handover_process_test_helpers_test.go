//go:build windows || linux

package agentconn

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/openabstractions/abstraction-identity/go/privatedir"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/diagnostic"
)

// copyHelperImage writes this test binary, plus extra bytes, to to.
func copyHelperImage(t *testing.T, to string, extra ...byte) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	in, err := os.Open(self)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := os.Create(to)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, in); err == nil && len(extra) != 0 {
		_, err = out.Write(extra)
	}
	if err != nil {
		out.Close()
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
}

type processHost struct {
	t       *testing.T
	session *mcp.ClientSession
	exited  chan error
	state   string
	ctx     context.Context
	record  *hostRecord
}

// startProcessHelper runs image as a helper with env added, in its own
// folder, and connects one host session to it.
func startProcessHelper(t *testing.T, image string, env ...string) *processHost {
	t.Helper()
	return startProcessHelperWithArgs(t, image, nil, env...)
}

func startProcessHelperWithArgs(t *testing.T, image string, args []string, env ...string) *processHost {
	t.Helper()
	return startProcessHelperHost(t, image, args, "2025-11-25", nil, env...)
}

func startProcessHelperHost(t *testing.T, image string, args []string, protocol string, clientOptions *mcp.ClientOptions, env ...string) *processHost {
	t.Helper()
	state := filepath.Join(t.TempDir(), "state")
	if err := privatedir.Ensure(state); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(image, append([]string{"--state-dir", state}, args...)...)
	cmd.Dir = t.TempDir()
	cmd.Env = append(append(os.Environ(), env...), "OA_HANDOVER_STATE="+state)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	p := &processHost{t: t, exited: make(chan error, 1), state: state}
	go func() { p.exited <- cmd.Wait() }()
	p.ctx = testCaller(t)
	ctx := p.ctx
	reader := stdout
	if clientOptions != nil {
		p.record = &hostRecord{out: io.Discard}
		reader = struct {
			io.Reader
			io.Closer
		}{Reader: io.TeeReader(stdout, p.record), Closer: stdout}
	}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "agent-app", Version: "1"}, clientOptions).Connect(ctx, &mcp.IOTransport{Reader: reader, Writer: stdin}, &mcp.ClientSessionOptions{ProtocolVersion: protocol})
	if err != nil {
		_ = cmd.Process.Kill()
		t.Fatal("initialize", err)
	}
	p.session = session
	t.Cleanup(func() {
		_ = session.Close()
		select {
		case <-p.exited:
		case <-time.After(testBound(t)):
			_ = cmd.Process.Kill()
			t.Error("the helper did not exit after stdio EOF")
		}
	})
	return p
}

func (p *processHost) call(name string, arguments map[string]any) string {
	p.t.Helper()
	out, err := p.session.CallTool(p.ctx, &mcp.CallToolParams{Name: name, Arguments: arguments})
	if err != nil {
		p.t.Fatal("the host session failed", err)
	}
	return out.Content[0].(*mcp.TextContent).Text
}

func (p *processHost) wait() string {
	return p.call(gateway.ToolMessagesWait, map[string]any{"wait_ms": 0})
}

// rowsReadAgain spaces two reads of the lifecycle record; the test's deadline
// ends the wait.
const rowsReadAgain = 100 * time.Millisecond

// rows waits until the shared lifecycle record holds want helpers. A helper's
// start, and its successor's, take as long as the host's load makes them; the
// wait ends at the test's deadline.
func (p *processHost) rows(want int) {
	p.t.Helper()
	for {
		rows := diagnostic.Read(context.Background(), p.state)
		if len(rows) == want {
			return
		}
		select {
		case <-p.ctx.Done():
			p.t.Fatalf("lifecycle rows: want %d, got %+v", want, rows)
		case <-time.After(rowsReadAgain):
		}
	}
}

func (*processHost) ChatLifecycle() bool { return true }
