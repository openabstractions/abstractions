package agentconn

import (
	"bytes"
	"context"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	chatpresence "github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/presence"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/openabstractions/abstraction-identity/go/privatedir"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/diagnostic"
)

func TestAgentDiagnosticC1DefaultOutputPreservesPanelContract(t *testing.T) {
	_, ctx, dir := mainDiagnosticFixture(t)
	for _, client := range []string{"claude", "codex"} {
		t.Run(client, func(t *testing.T) {
			emit := func(include bool) []byte {
				t.Helper()
				var out, diagnostic bytes.Buffer
				if client == "claude" {
					args := []string{"connections", "claude", "--state-dir", dir}
					if include {
						args = append(args, "--helper-lifecycle")
					}
					if code := claudeConnectionsCommand(args, &out, &diagnostic); code != 0 {
						t.Fatal(code, diagnostic.String())
					}
				} else {
					options := codexSetupOptions{action: "connections", state: dir, helperLifecycle: include}
					page := codexSetupPage{Outcome: "page", Scope: "user", Registration: "absent", Name: "OpenAbstractions"}
					if err := writeCodexSetupPage(ctx, options, page, &out); err != nil {
						t.Fatal(err)
					}
				}
				return out.Bytes()
			}
			golden, err := os.ReadFile(filepath.Join("testdata", "helper-cause-"+client+"-default.json"))
			if err != nil {
				t.Fatal(err)
			}
			if raw := emit(false); !bytes.Equal(bytes.TrimSpace(raw), bytes.TrimSpace(golden)) {
				t.Fatalf("default output changed: %s", raw)
			}
			if raw := emit(true); !bytes.Contains(raw, []byte(`"helper_lifecycle":[{`)) {
				t.Fatalf("requested diagnostic absent: %s", raw)
			}
		})
	}
	for _, raw := range []string{"[]", `[{"pid":1,"cause":"private injected text"}]`} {
		if err := os.WriteFile(filepath.Join(dir, diagnostic.Name), []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		if err := writeCodexSetupPage(ctx, codexSetupOptions{action: "connections", state: dir, helperLifecycle: true}, codexSetupPage{Outcome: "page"}, &out); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out.String(), "helper_lifecycle") {
			t.Fatal(out.String())
		}
		out.Reset()
		if code := claudeConnectionsCommand([]string{"connections", "claude", "--state-dir", dir, "--helper-lifecycle"}, &out, &bytes.Buffer{}); code != 0 || strings.Contains(out.String(), "helper_lifecycle") {
			t.Fatal(code, out.String())
		}
	}
}

func TestAgentDiagnosticBackendStartupNeverClaimsStdio(t *testing.T) {
	_, ctx, dir := mainDiagnosticFixture(t)
	served, presence := 0, 0
	err := serveAgentConnection(ctx, func(context.Context) { presence++ }, nil, func(context.Context, gateway.Backend) error { served++; return nil })
	rows := diagnostic.Read(ctx, dir)
	if err == nil || served != 0 || presence != 0 || len(rows) != 1 || rows[0].Phase != "connection_end" || rows[0].Cause != "error" {
		t.Fatal(err, served, presence, rows)
	}
}

func mainDiagnosticFixture(t *testing.T) (*diagnostic.Diagnostic, context.Context, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "state")
	if err := privatedir.Ensure(dir); err != nil {
		t.Fatal(err)
	}
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	d := diagnostic.New(testCaller(t), dir, program)
	if d == nil {
		t.Fatal("diagnostic unavailable")
	}
	t.Cleanup(d.Close)
	return d, diagnostic.With(context.Background(), d), dir
}

func TestAgentDiagnosticNormalStdioAndParent(t *testing.T) {
	for _, parent := range []bool{false, true} {
		t.Run(map[bool]string{false: "stdio", true: "parent"}[parent], func(t *testing.T) {
			d, base, dir := mainDiagnosticFixture(t)
			ctx, cancel := context.WithCancel(base)
			d.SetParent(ctx)
			defer cancel()
			err := serveAgentConnection(ctx, func(ctx context.Context) { <-ctx.Done() }, &agentMCPFixtureBackend{}, func(context.Context, gateway.Backend) error {
				if parent {
					cancel()
				}
				return nil
			})
			if !parent && err != nil {
				t.Fatal(err)
			}
			rows := diagnostic.Read(base, dir)
			want := "stdio_end"
			if parent {
				want = "parent_end"
			}
			if len(rows) != 1 || rows[0].Phase != want {
				t.Fatal(rows)
			}
		})
	}
}

func TestAgentAdmissionEndStopsReceivingAsRefused(t *testing.T) {
	for _, before := range []string{"watching", "binding_unavailable", "observation_unavailable"} {
		t.Run(before, func(t *testing.T) {
			_, ctx, dir := mainDiagnosticFixture(t)
			thread, nativeContext := "11111111-1111-4111-8111-111111111111", "native-00000000000000000000000000000001"
			diagnostic.ObserveReceiving(ctx, "watching", thread, nativeContext)
			diagnostic.ObserveReceiving(ctx, before, thread, nativeContext)
			parkAgentConnection(ctx, chatpresence.At(chatpresence.StepInboxOpen, &chatpresence.InboxOutcomeError{Outcome: msg.OutcomeForbidden}))
			diagnostic.ObserveReceiving(ctx, "resuming", thread, nativeContext)
			rows := diagnostic.Read(testCaller(t), dir)
			if len(rows) != 1 || rows[0].Phase != "admission_end" || rows[0].Cause != "inbox_forbidden" || rows[0].LastLossStep != chatpresence.StepInboxOpen {
				t.Fatalf("lifecycle %+v", rows)
			}
			if r := rows[0].Receiving; r == nil || r.Stage != "stopped" || r.Reason != "admission_refused" || r.Thread != thread {
				t.Fatalf("receiving %+v, want stopped/admission_refused", r)
			}
		})
	}
}

func TestAgentAdmissionEndWritesOneStderrLine(t *testing.T) {
	_, ctx, _ := mainDiagnosticFixture(t)
	var stderr bytes.Buffer
	var mu sync.Mutex
	previous := agentStderr
	agentStderr = writerFunc(func(p []byte) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		return stderr.Write(p)
	})
	t.Cleanup(func() { agentStderr = previous })
	var wg sync.WaitGroup
	for _, step := range []string{chatpresence.StepInboxOpen, chatpresence.StepChatInboxOpen} {
		wg.Add(1)
		go func(step string) {
			defer wg.Done()
			parkAgentConnection(ctx, chatpresence.At(step, &chatpresence.InboxOutcomeError{Outcome: msg.OutcomeForbidden}))
		}(step)
	}
	wg.Wait()
	mu.Lock()
	defer mu.Unlock()
	if lines := strings.Count(stderr.String(), "\n"); lines != 1 {
		t.Fatalf("stderr has %d lines, want 1: %q", lines, stderr.String())
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }
