package example

import (
	"bufio"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/oatest/agent"
	"github.com/openabstractions/abstractions/examples/agent-plug/internal/personfolders"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/plug"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/plug/plugtest"
)

// The plug reads example-agent's configuration folder when nothing names
// its home.
func TestHomeDefaultsToTheConfigFolder(t *testing.T) {
	t.Setenv(HomeVariable, "")
	config, err := os.UserConfigDir()
	if err != nil {
		t.Skip(err)
	}
	if got, want := Home(), filepath.Join(config, "example-agent"); got != want {
		t.Fatalf("Home() = %q, want %q", got, want)
	}
}

// wakePointer is a wake pointer as the plug gives a woken turn.
const wakePointer = "OpenAbstractions: new message. Read it with oa_messages_read, ticket 0123abcd."

// recorderEnv makes the test binary an MCP server that appends each
// tools/call's params to the file the variable names.
const recorderEnv = "EXAMPLE_PLUG_RECORDER"

func TestMain(m *testing.M) {
	if code, ok := contractMain(); ok {
		os.Exit(code)
	}
	if path := os.Getenv(recorderEnv); path != "" {
		record(path)
		return
	}
	os.Exit(personfolders.Main(m))
}

func record(path string) {
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		var msg struct {
			ID     any             `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if json.Unmarshal(in.Bytes(), &msg) != nil || msg.ID == nil {
			continue
		}
		result := map[string]any{}
		if msg.Method == "tools/call" {
			os.WriteFile(path+".home", []byte(Home()), 0o600)
			f, _ := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
			f.Write(append(msg.Params, '\n'))
			f.Close()
			// A woken turn reads one waiting message and replies to it.
			var call struct{ Name string }
			_ = json.Unmarshal(msg.Params, &call)
			outcome := "sent"
			if call.Name == "oa_messages_read" {
				outcome = "page"
			}
			result["content"] = []any{}
			result["structuredContent"] = map[string]any{"outcome": outcome, "messages": []any{map[string]any{"header": map[string]any{"message_id": "m1"}}}}
		}
		line, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": result})
		os.Stdout.Write(append(line, '\n'))
	}
}

// fixture builds example-agent into a fresh home and returns its Host, with
// the test binary standing in for the plug as the chats' MCP server.
func fixture(t *testing.T) (Host, string) {
	t.Helper()
	root := t.TempDir()
	out, err := exec.CommandContext(t.Context(), "go", "build", "-o", Executable(root), "./cmd/example-agent").CombinedOutput()
	if err != nil {
		t.Fatalf("build example-agent: %v\n%s", err, out)
	}
	if err := os.WriteFile(filepath.Join(root, "bin", "version"), []byte("1.2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	calls := filepath.Join(root, "calls.jsonl")
	t.Setenv(recorderEnv, calls)
	return Host{Root: root, Plug: self}, calls
}

// agentRun runs example-agent with args, as a hook or a turn command does.
func agentRun(t *testing.T, h Host, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), Executable(h.Root), append([]string{"--home", h.Root}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("example-agent %v: %v\n%s", args, err, out)
	}
}

// runTurn runs the command the Host returns for turn.
func runTurn(t *testing.T, h Host, turn plug.Turn) {
	t.Helper()
	c, err := h.TurnCommand(t.Context(), turn)
	if err != nil {
		t.Fatalf("TurnCommand(%+v) = %v", turn, err)
	}
	cmd := exec.CommandContext(t.Context(), c.Program, c.Args...)
	cmd.Dir, cmd.Env = c.Dir, append(os.Environ(), c.Env...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("turn %v: %v\n%s", c.Args, err, out)
	}
}

// TestReferencePlug drives the reference plug's Host and example-agent for
// each capability row a plug reaches. Package plug serves rows 2-5, 12 and
// 31 the same way for every plug, so their cases check only that
// example-agent's settings start the plug as the chats' MCP server. Serve's
// TestExampleIntegrationThroughTheRegistry runs a plug built from package
// plug, with its own fixture Host, through the real registry.
func TestReferencePlug(t *testing.T) {
	h, calls := fixture(t)
	if err := h.UpdateConnection(t.Context()); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	isPlugServer := func(t *testing.T) {
		raw, err := os.ReadFile(filepath.Join(h.Root, "settings.json"))
		var s Settings
		if err != nil || json.Unmarshal(raw, &s) != nil || s.MCP.Command != h.Plug {
			t.Fatalf("example-agent's settings %s do not start the plug", raw)
		}
	}

	t.Run("hostContract", func(t *testing.T) {
		plugtest.Check(t, h, plugtest.Fixture{
			Installed: true,
			ChatMeta:  []byte(`{"example/session":"c1","example/title":"Plan"}`),
			Turns:     []plug.Turn{{Inbox: "i1", Pointer: "p"}, {Inbox: "i1", Pointer: "p", Resume: &plug.Resume{HostChat: "c1"}}},
			Connects:  true,
		})
		if err := h.UpdateConnection(ctx); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("row01_open_mailbox", func(t *testing.T) {
		agentRun(t, h, "open", "c1", "Plan")
		agentRun(t, h, "say", "c1", "hello")
		raw, _ := os.ReadFile(calls)
		lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
		var first struct {
			Name string          `json:"name"`
			Meta json.RawMessage `json:"_meta"`
		}
		if len(lines) != 2 || json.Unmarshal([]byte(lines[0]), &first) != nil || first.Name != ToolChatStart || !strings.Contains(lines[1], ToolPersonTurn) {
			t.Fatalf("hook calls %q", lines)
		}
		if home, _ := os.ReadFile(calls + ".home"); string(home) != h.Root {
			t.Fatalf("the plug a hook started reads home %q, want %q", home, h.Root)
		}
		chat, err := h.ChatOf(ctx, first.Meta)
		if err != nil || chat.ChatID != "c1" || chat.ChatTitle != "Plan" {
			t.Fatalf("ChatOf(%s) = %+v, %v", first.Meta, chat, err)
		}
	})
	for _, row := range []string{"row02_send", "row03_reply", "row04_wait", "row05_list_chats", "row12_watch_mailbox"} {
		t.Run(row, isPlugServer)
	}
	t.Run("row06_open_chat_turn", func(t *testing.T) {
		if open, err := h.Running(ctx); err != nil || !open {
			t.Fatalf("Running with a chat open = %v, %v", open, err)
		}
		runTurn(t, h, plug.Turn{Inbox: "i1", Pointer: "ptr-open"})
		if raw, _ := os.ReadFile(filepath.Join(h.Root, "queue")); string(raw) != "i1 ptr-open\n" {
			t.Fatalf("queue %q", raw)
		}
	})
	t.Run("row07_wake_closed_chat", func(t *testing.T) {
		agentRun(t, h, "close", "c1")
		if open, _ := h.Running(ctx); open {
			t.Fatal("Running after close")
		}
		runTurn(t, h, plug.Turn{Inbox: "i1", Pointer: wakePointer, Resume: &plug.Resume{HostChat: "c1"}})
	})
	t.Run("row08_wake_ticket", func(t *testing.T) {
		chats, _ := Store{Home: h.Root}.Read()
		turns := chats["c1"].Turns
		if len(turns) == 0 || turns[len(turns)-1] != "woken: "+wakePointer {
			t.Fatalf("the woken turn did not start with the pointer: %q", turns)
		}
	})
	t.Run("row22_connection", func(t *testing.T) {
		if err := h.RemoveConnection(ctx); err != nil {
			t.Fatal(err)
		}
		if c, _ := h.Connection(ctx); c.Connected || c.Detail == "" {
			t.Fatalf("after remove %+v", c)
		}
		if err := h.UpdateConnection(ctx); err != nil {
			t.Fatal(err)
		}
		if c, _ := h.Connection(ctx); !c.Connected {
			t.Fatalf("after update %+v", c)
		}
	})
	t.Run("row31_reply_only", func(t *testing.T) {
		app, _ := os.ReadFile("cmd/oa-example-integration/application-manifest.json")
		panel, _ := os.ReadFile("cmd/oa-example-integration/panel-manifest.json")
		docs, err := agent.CheckDocuments(app, panel)
		if err != nil {
			t.Fatal(err)
		}
		if docs.Panel.Wake == nil || !docs.Panel.Wake.LimitsHostTools {
			t.Fatal("the panel manifest does not limit example-agent's tools in a woken turn")
		}
		if args := docs.Application.Host.Arguments; len(args) != 1 || args[0] != plug.InstanceArgument {
			t.Fatalf("the start recipe passes %q", args)
		}
		isPlugServer(t)
	})
}
