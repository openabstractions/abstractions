package agentconn

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	facade "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// metaHost is a fixture Host that reads the chat from the call's _meta.
type metaHost struct{}

func (metaHost) ChatOf(_ context.Context, meta []byte) (wire.ChatBinding, error) {
	var m struct {
		Chat  string `json:"example/chat"`
		Title string `json:"example/title"`
	}
	if json.Unmarshal(meta, &m) != nil || m.Chat == "" {
		return wire.ChatBinding{}, context.Canceled
	}
	return wire.ChatBinding{ChatID: m.Chat, ChatTitle: m.Title}, nil
}

// TestChatStartBindsTheHostChat: oa_chat_start places the connection in the
// chat the Host reads from _meta and opens its mailbox under the Host's
// title; a call naming another chat is refused; oa_chat_end ends it.
func TestChatStartBindsTheHostChat(t *testing.T) {
	shortenAgentTiming(t)
	runtime := newChaosRuntime()
	const application, source = "example-integration", "source-1"
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	presence, err := runtime.Announce(ctx, facade.ApplicationPresence{Application: application, LeaseMs: 60000, Contexts: []facade.ApplicationContext{{Name: source}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runtime.InboxOpenChat(presence.Instance, source, "", wire.ChatBinding{}); err != nil {
		t.Fatal(err)
	}
	bound, err := bindMessagesBackend(new(chaosBackend), application, presence.Instance, source, func(context.Context) (nativeMessages, error) { return openCodeTitleView{runtime}, nil })
	if err != nil {
		t.Fatal(err)
	}
	b := bound.(*messagesBackend)
	configureInertChatPresence(b, runtime)
	st, ct := mcp.NewInMemoryTransports()
	done := make(chan error, 1)
	go func() { done <- hostChatServe(metaHost{})(ctx, gateway.NewServer(b), b, agentServe{transport: st}) }()
	session, err := mcp.NewClient(&mcp.Implementation{Name: "host", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { session.Close(); cancel(); <-done }()
	call := func(name, chat string) (string, bool) {
		t.Helper()
		params := &mcp.CallToolParams{Name: name, Arguments: map[string]any{}}
		params.SetMeta(map[string]any{"example/chat": chat, "example/title": "Plan the trip"})
		out, err := session.CallTool(ctx, params)
		if err != nil {
			t.Fatal(err)
		}
		return out.Content[0].(*mcp.TextContent).Text, out.IsError
	}
	text, failed := call(ToolChatStart, "chat-1")
	for failed && ctx.Err() == nil && strings.Contains(text, "unavailable") {
		text, failed = call(ToolChatStart, "chat-1")
	}
	if failed || !strings.Contains(text, `"observed"`) {
		t.Fatalf("start: %s", text)
	}
	runtime.mu.Lock()
	titled := false
	for _, claim := range runtime.chatBindings {
		titled = titled || claim.ChatID == "chat-1" && claim.ChatTitle == "Plan the trip"
	}
	runtime.mu.Unlock()
	if !titled {
		t.Fatal("the chat's mailbox does not carry the Host's chat and title")
	}
	if text, failed := call(ToolChatStart, "chat-2"); !failed {
		t.Fatalf("another chat bound the same connection: %s", text)
	}
	if text, failed := call(ToolChatEnd, "chat-1"); failed || !strings.Contains(text, `"ended"`) {
		t.Fatalf("end: %s", text)
	}
}

// TestChatStartLatchesNoKeyInAReplyOnlyTurn: in a turn another agent's
// message woke, the model can call oa_chat_end and oa_chat_start, which the
// turn keeps for the host piece. A key it passes to oa_chat_start does not
// become the adapter key, so its turn signal on oa_messages_watch leaves the
// turn reply-only.
func TestChatStartLatchesNoKeyInAReplyOnlyTurn(t *testing.T) {
	shortenAgentTiming(t)
	runtime := newChaosRuntime()
	const application, source = "example-integration", "source-1"
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	presence, err := runtime.Announce(ctx, facade.ApplicationPresence{Application: application, LeaseMs: 60000, Contexts: []facade.ApplicationContext{{Name: source}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runtime.InboxOpenChat(presence.Instance, source, "", wire.ChatBinding{}); err != nil {
		t.Fatal(err)
	}
	bound, err := bindMessagesBackend(new(chaosBackend), application, presence.Instance, source, func(context.Context) (nativeMessages, error) { return openCodeTitleView{runtime}, nil })
	if err != nil {
		t.Fatal(err)
	}
	b := bound.(*messagesBackend)
	configureInertChatPresence(b, runtime)
	server := gateway.NewServer(b)
	st, ct := mcp.NewInMemoryTransports()
	done := make(chan error, 1)
	go func() { done <- hostChatServe(metaHost{})(ctx, server, b, agentServe{transport: st}) }()
	session, err := mcp.NewClient(&mcp.Implementation{Name: "host", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { session.Close(); cancel(); <-done }()
	call := func(name string, arguments map[string]any) (string, bool) {
		t.Helper()
		params := &mcp.CallToolParams{Name: name, Arguments: arguments}
		params.SetMeta(map[string]any{"example/chat": "chat-1"})
		out, err := session.CallTool(ctx, params)
		if err != nil {
			t.Fatal(err)
		}
		return out.Content[0].(*mcp.TextContent).Text, out.IsError
	}
	text, failed := call(ToolChatStart, map[string]any{})
	for failed && ctx.Err() == nil && strings.Contains(text, "unavailable") {
		text, failed = call(ToolChatStart, map[string]any{})
	}
	if failed {
		t.Fatalf("start: %s", text)
	}
	b.replyOnly.Begin([]string{"app:oa-codex-integration"})
	key := strings.Repeat("ab", 16)
	call(ToolChatEnd, map[string]any{})
	for text, failed = call(ToolChatStart, map[string]any{"adapter_key": key}); !failed && ctx.Err() == nil && strings.Contains(text, "unavailable"); {
		text, failed = call(ToolChatStart, map[string]any{"adapter_key": key})
	}
	call(gateway.ToolMessagesWatch, map[string]any{"wait_ms": 0, "adapter_key": key, "turn": "ended"})
	if !b.replyOnly.Active() {
		t.Fatal("a key the model passed to oa_chat_start ended the reply-only turn")
	}
}

// launchHost is a fixture Host that names chat-1 from its environment and
// reports the chat's folder as cwd.
type launchHost struct{ cwd *atomic.Pointer[string] }

func (h launchHost) ChatOf(context.Context, []byte) (wire.ChatBinding, error) {
	return wire.ChatBinding{ChatID: "chat-1", Launch: &wire.ChatLaunch{Session: "chat-1", Cwd: *h.cwd.Load(), Origin: wire.ChatOriginCli, Mode: wire.ChatModeDefault}}, nil
}

// TestHostChatOpensWithTheHostsLaunch: the chat's inbox opens with the
// launch ChatOf returned. A launch naming a missing folder is dropped, the
// inbox opens without it, and the chat's calls still serve. A folder removed
// while the chat is open drops the launch accepted before.
func TestHostChatOpensWithTheHostsLaunch(t *testing.T) {
	shortenAgentTiming(t)
	folder, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for name, cwd := range map[string]string{"existing folder": folder, "missing folder": filepath.Join(folder, "missing"), "removed folder": filepath.Join(folder, "removed")} {
		t.Run(name, func(t *testing.T) {
			if name == "removed folder" {
				if err := os.Mkdir(cwd, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			reported := new(atomic.Pointer[string])
			reported.Store(&cwd)
			runtime := newChaosRuntime()
			const application, source = "example-integration", "source-1"
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			presence, err := runtime.Announce(ctx, facade.ApplicationPresence{Application: application, LeaseMs: 60000, Contexts: []facade.ApplicationContext{{Name: source}}})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := runtime.InboxOpenChat(presence.Instance, source, "", wire.ChatBinding{}); err != nil {
				t.Fatal(err)
			}
			bound, err := bindMessagesBackend(new(chaosBackend), application, presence.Instance, source, func(context.Context) (nativeMessages, error) { return openCodeTitleView{runtime}, nil })
			if err != nil {
				t.Fatal(err)
			}
			b := bound.(*messagesBackend)
			configureInertChatPresence(b, runtime)
			st, ct := mcp.NewInMemoryTransports()
			done := make(chan error, 1)
			go func() {
				done <- hostChatServe(launchHost{cwd: reported})(ctx, gateway.NewServer(b), b, agentServe{transport: st})
			}()
			session, err := mcp.NewClient(&mcp.Implementation{Name: "host", Version: "1"}, nil).Connect(ctx, ct, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { session.Close(); cancel(); <-done }()
			call := func() {
				t.Helper()
				for {
					out, err := session.CallTool(ctx, &mcp.CallToolParams{Name: ToolChatStart, Arguments: map[string]any{}})
					if err != nil {
						t.Fatal(err)
					}
					text := out.Content[0].(*mcp.TextContent).Text
					if out.IsError && ctx.Err() == nil && strings.Contains(text, "unavailable") {
						continue
					}
					if out.IsError || !strings.Contains(text, `"observed"`) {
						t.Fatalf("start: %s", text)
					}
					return
				}
			}
			call()
			runtime.mu.Lock()
			var launch *wire.ChatLaunch
			found := false
			for _, claim := range runtime.chatBindings {
				if claim.ChatID == "chat-1" {
					found, launch = true, claim.Launch
				}
			}
			runtime.mu.Unlock()
			if !found {
				t.Fatal("the chat's inbox did not open")
			}
			if cwd != filepath.Join(folder, "missing") && (launch == nil || launch.Cwd != cwd || launch.Session != "chat-1") {
				t.Fatalf("the inbox opened with launch %+v; want the Host's", launch)
			}
			if cwd == filepath.Join(folder, "missing") && launch != nil {
				t.Fatalf("the inbox opened with a launch over a missing folder: %+v", launch)
			}
			if name != "removed folder" {
				return
			}
			if err := os.Remove(cwd); err != nil {
				t.Fatal(err)
			}
			call()
			b.chatMu.Lock()
			kept := b.chatLaunch
			var renewed *wire.ChatLaunch
			if b.chatReceiver != nil {
				b.chatReceiver.status.routingMu.Lock()
				renewed = b.chatReceiver.status.chatLaunch
				b.chatReceiver.status.routingMu.Unlock()
			}
			b.chatMu.Unlock()
			if kept != nil || renewed != nil {
				t.Fatalf("the chat keeps a launch over a removed folder: %+v %+v", kept, renewed)
			}
		})
	}
}
