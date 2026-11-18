package agentconn

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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
	_, diagnosticContext, _ := mainDiagnosticFixture(t)
	ctx, cancel := context.WithCancel(diagnosticContext)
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
		done <- hostChatServe(metaHost{}, nil)(ctx, gateway.NewServer(b), b, agentServe{transport: st})
	}()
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
	_, diagnosticContext, _ := mainDiagnosticFixture(t)
	ctx, cancel := context.WithCancel(diagnosticContext)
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
	go func() { done <- hostChatServe(metaHost{}, nil)(ctx, server, b, agentServe{transport: st}) }()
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
				done <- hostChatServe(launchHost{cwd: reported}, nil)(ctx, gateway.NewServer(b), b, agentServe{transport: st})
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

type wakingHost struct {
	mu      sync.Mutex
	turns   []string
	decline bool
	refuse  bool
}

func (h *wakingHost) ChatOf(context.Context, []byte) (wire.ChatBinding, error) {
	return wire.ChatBinding{ChatID: "11111111-1111-1111-1111-111111111111"}, nil
}

func (h *wakingHost) StartsOpenTurns() bool { return true }

func (h *wakingHost) StartTurn(_ context.Context, inbox, pointer, hostChat string) (bool, error) {
	h.mu.Lock()
	if h.decline {
		h.mu.Unlock()
		return false, nil
	}
	if h.refuse {
		h.mu.Unlock()
		return false, errors.New("refused")
	}
	h.turns = append(h.turns, inbox+"|"+pointer+"|"+hostChat)
	h.mu.Unlock()
	return true, nil
}

func (h *wakingHost) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.turns)
}

// openHostChat binds host's open chat through oa_chat_start and returns
// the chat's state folder, a delivery and a wait for the receiver to finish it.
func openHostChat(t *testing.T, host *wakingHost) (*chaosRuntime, string, func(), func()) {
	t.Helper()
	runtime := newChaosRuntime()
	const application, source = "example-integration", "source-1"
	_, diagnosticContext, stateDir := mainDiagnosticFixture(t)
	ctx, cancel := context.WithCancel(diagnosticContext)
	t.Cleanup(cancel)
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
		done <- hostChatServe(host, nil)(ctx, gateway.NewServer(b), b, agentServe{transport: st})
	}()
	session, err := mcp.NewClient(&mcp.Implementation{Name: "host", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { session.Close(); cancel(); <-done })
	params := &mcp.CallToolParams{Name: ToolChatStart, Arguments: map[string]any{}}
	params.SetMeta(map[string]any{"example/chat": "chat-1"})
	for {
		out, err := session.CallTool(ctx, params)
		if err != nil {
			t.Fatal(err)
		}
		if !out.IsError {
			break
		}
		if ctx.Err() != nil {
			t.Fatal("start timed out")
		}
	}
	// The next long poll carries the revision the receiver finished.
	// Wait for it before checking suppression or editing the ticket.
	waitObserved := func() {
		t.Helper()
		const limit = 10 * time.Second
		deadline := time.Now().Add(min(limit, testBound(t)))
		for {
			runtime.mu.Lock()
			observed := runtime.lastHeaderWait == runtime.headerRevision()
			runtime.mu.Unlock()
			if observed {
				return
			}
			if time.Now().After(deadline) {
				t.Fatal("receiver did not finish the offered wake")
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	return runtime, stateDir, runtime.deliver, waitObserved
}

func TestHostChatWakeRunsOpenChatTurn(t *testing.T) {
	shortenAgentTiming(t)
	host := &wakingHost{}
	_, stateDir, deliver, waitObserved := openHostChat(t, host)
	deliver()
	waitObserved()
	if host.count() != 1 {
		t.Fatalf("turns started = %d, want 1", host.count())
	}
	deliver()
	waitObserved()
	if host.count() != 1 {
		t.Fatalf("a second message while the first is unread started %d turns", host.count())
	}
	tickets := filepath.Join(stateDir, "wake-tickets.json")
	raw, err := os.ReadFile(tickets)
	if err != nil {
		t.Fatal(err)
	}
	var book map[string]any
	if err := json.Unmarshal(raw, &book); err != nil {
		t.Fatal(err)
	}
	threads, _ := book["Threads"].(map[string]any)
	for _, rows := range threads {
		for _, row := range rows.([]any) {
			row.(map[string]any)["Read"] = true
		}
	}
	raw, err = json.Marshal(book)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tickets, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	deliver()
	waitObserved()
	if host.count() != 2 {
		t.Fatalf("turns started = %d, want 2", host.count())
	}
}

// TestOpenChatWakeFailureReachesTheRuntime: an open chat's wake that starts
// no turn writes one log line and states wake_unsupported to the runtime
// through TurnWake.
func TestOpenChatWakeFailureReachesTheRuntime(t *testing.T) {
	shortenAgentTiming(t)
	var logged strings.Builder
	var mu sync.Mutex
	log.SetOutput(lockedWriter{&mu, &logged})
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	host := &wakingHost{decline: true}
	runtime, _, deliver, waitObserved := openHostChat(t, host)
	deliver()
	waitObserved()
	mu.Lock()
	text := logged.String()
	mu.Unlock()
	if host.count() != 0 || !strings.Contains(text, "open chat wake did not start") {
		t.Fatalf("turns %d, log %q", host.count(), text)
	}
	runtime.mu.Lock()
	stated := slices.Clone(runtime.wakeBlocked)
	runtime.mu.Unlock()
	if len(stated) != 1 || stated[0] != wire.WakeBlockedWakeUnsupported {
		t.Fatalf("blocked statements %v, want one wake_unsupported", stated)
	}
}

type lockedWriter struct {
	mu *sync.Mutex
	b  *strings.Builder
}

func (w lockedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.Write(p)
}
