package agentconn

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	bound, err := bindMessagesBackend(new(chaosBackend), application, presence.Instance, source, func(context.Context) (nativeMessages, error) { return chatTitleView{runtime}, nil })
	if err != nil {
		t.Fatal(err)
	}
	b := bound.(*messagesBackend)
	configureInertChatPresence(b, runtime)
	st, ct := mcp.NewInMemoryTransports()
	done := make(chan error, 1)
	go func() {
		done <- hostChatServe(metaHost{})(ctx, gateway.NewServer(b), b, agentServe{transport: st})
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
	bound, err := bindMessagesBackend(new(chaosBackend), application, presence.Instance, source, func(context.Context) (nativeMessages, error) { return chatTitleView{runtime}, nil })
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
			bound, err := bindMessagesBackend(new(chaosBackend), application, presence.Instance, source, func(context.Context) (nativeMessages, error) { return chatTitleView{runtime}, nil })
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

func (h *wakingHost) StartTurn(_ context.Context, inbox, pointer, hostChat string, _ WakeIssued) (bool, error) {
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
	return openHostChatWith(t, host)
}

// openHostChatWith is openHostChat for any open-turn host.
func openHostChatWith(t *testing.T, host HostChat) (*chaosRuntime, string, func(), func()) {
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
	bound, err := bindMessagesBackend(new(chaosBackend), application, presence.Instance, source, func(context.Context) (nativeMessages, error) { return chatTitleView{runtime}, nil })
	if err != nil {
		t.Fatal(err)
	}
	b := bound.(*messagesBackend)
	configureInertChatPresence(b, runtime)
	st, ct := mcp.NewInMemoryTransports()
	done := make(chan error, 1)
	go func() {
		done <- hostChatServe(host)(ctx, gateway.NewServer(b), b, agentServe{transport: st})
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

// TestHostChatWakeRunsOpenChatTurn: each new message starts one turn in an
// open chat, also while an earlier pointer is unread. The first message's
// pointer stays unread throughout.
func TestHostChatWakeRunsOpenChatTurn(t *testing.T) {
	shortenAgentTiming(t)
	host := &wakingHost{}
	_, _, deliver, waitObserved := openHostChat(t, host)
	for want := 1; want <= 3; want++ {
		deliver()
		waitObserved()
		if got := host.count(); got != want {
			t.Fatalf("turns started after message %d = %d, want %d", want, got, want)
		}
	}
	host.mu.Lock()
	turns := slices.Clone(host.turns)
	host.mu.Unlock()
	slices.Sort(turns)
	if distinct := slices.Compact(turns); len(distinct) != 3 {
		t.Fatalf("pointers repeat a ticket: %d distinct of 3", len(distinct))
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

// TestChatStartHeadersWatch: oa_chat_start offers the headers_watch opt-in
// to any host piece; a watch without the call's adapter_key, or one reusing
// that key as its id, is invalid; a watch start is never replayed to a
// successor.
func TestChatStartHeadersWatch(t *testing.T) {
	const watchKey = "123456789012345678901234567890ab"
	const adapterKey = "123456789012345678901234567890cd"
	if !agentPrivateStart(ToolChatStart, json.RawMessage(`{"adapter_key":"`+adapterKey+`","headers_watch":{"watch":"`+watchKey+`"}}`)) {
		t.Fatal("a chat start with a headers watch entered the handover replay")
	}
	if agentPrivateStart(ToolChatStart, json.RawMessage(`{"chat_title":"Plan"}`)) {
		t.Fatal("an ordinary chat start left the handover replay")
	}
	ctx := testCaller(t)
	server := mcp.NewServer(&mcp.Implementation{Name: "helper", Version: "1"}, nil)
	addHostChatTools(server, &hostChatBinding{lifetime: ctx, lifecycle: true})
	st, ct := mcp.NewInMemoryTransports()
	served, err := server.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer served.Close()
	session, err := mcp.NewClient(&mcp.Implementation{Name: "host", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	tools, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	offered := false
	for _, tool := range tools.Tools {
		if tool.Name == ToolChatStart {
			raw, _ := json.Marshal(tool.InputSchema)
			offered = strings.Contains(string(raw), `"headers_watch"`)
		}
	}
	if !offered {
		t.Fatal("oa_chat_start offers no headers_watch")
	}
	for _, arguments := range []map[string]any{
		{"headers_watch": map[string]any{"watch": watchKey}},
		{"adapter_key": adapterKey, "headers_watch": map[string]any{"watch": adapterKey}},
	} {
		out, err := session.CallTool(ctx, &mcp.CallToolParams{Name: ToolChatStart, Arguments: arguments})
		if err != nil {
			t.Fatal(err)
		}
		if text := out.Content[0].(*mcp.TextContent).Text; !out.IsError || !strings.Contains(text, `"invalid"`) {
			t.Fatalf("%v answered %s", arguments, text)
		}
	}
}

// TestChatStartHeadersWatchFollowsTheAdapterKey: a chat start whose
// adapter_key the connection accepts starts the headers push and answers its
// watch id; a later start with another key is refused for its adapter_key
// and starts nothing.
func TestChatStartHeadersWatchFollowsTheAdapterKey(t *testing.T) {
	const watchKey = "123456789012345678901234567890ab"
	const adapterKey = "123456789012345678901234567890cd"
	const otherKey = "123456789012345678901234567890ef"
	shortenAgentTiming(t)
	runtime := newChaosRuntime()
	const application, source = "example-integration", "source-1"
	provenTurnHost(t, application)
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
	bound, err := bindMessagesBackend(new(chaosBackend), application, presence.Instance, source, func(context.Context) (nativeMessages, error) { return chatTitleView{runtime}, nil })
	if err != nil {
		t.Fatal(err)
	}
	b := bound.(*messagesBackend)
	configureInertChatPresence(b, runtime)
	stdio := newAgentStdio(eofReader{}, &bytes.Buffer{}, nil, nil, nil)
	setProcessAgentStdio(stdio)
	t.Cleanup(func() { setProcessAgentStdio(nil) })
	var started []string
	saved := startChatHeadersWatch
	startChatHeadersWatch = func(_ *messagesBackend, _, _ context.Context, s *agentStdio, _ *messagesBackend, key string) bool {
		if s != stdio {
			t.Error("the watch started on another stdio")
		}
		started = append(started, key)
		return true
	}
	t.Cleanup(func() { startChatHeadersWatch = saved })
	st, ct := mcp.NewInMemoryTransports()
	done := make(chan error, 1)
	go func() {
		done <- hostChatServe(metaHost{})(ctx, gateway.NewServer(b), b, agentServe{transport: st})
	}()
	session, err := mcp.NewClient(&mcp.Implementation{Name: "host", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { session.Close(); cancel(); <-done }()
	start := func(key string) map[string]any {
		t.Helper()
		params := &mcp.CallToolParams{Name: ToolChatStart, Arguments: map[string]any{"adapter_key": key, "headers_watch": map[string]any{"watch": watchKey}}}
		params.SetMeta(map[string]any{"example/chat": "chat-1"})
		for {
			out, err := session.CallTool(ctx, params)
			if err != nil {
				t.Fatal(err)
			}
			text := out.Content[0].(*mcp.TextContent).Text
			var answer map[string]any
			if json.Unmarshal([]byte(text), &answer) != nil {
				t.Fatalf("answer %s", text)
			}
			if !strings.Contains(text, `"unavailable"`) || ctx.Err() != nil {
				return answer
			}
		}
	}
	if answer := start(adapterKey); answer["headers_watch"] != watchKey || len(started) != 1 || started[0] != watchKey {
		t.Fatalf("an accepted key's watch: %v, started %q", answer, started)
	}
	answer := start(otherKey)
	if !strings.Contains(fmt.Sprint(answer), "refused") || !strings.Contains(fmt.Sprint(answer), "adapter_key") || len(started) != 1 {
		t.Fatalf("another key: %v, started %q", answer, started)
	}
}

func (metaHost) ChatLifecycle() bool { return true }

func (launchHost) ChatLifecycle() bool { return true }

func (*wakingHost) ChatLifecycle() bool { return true }

// openToolsHost is a wakingHost whose program keeps its own tools in a
// woken turn, as Codex declares.
type openToolsHost struct{ *wakingHost }

func (openToolsHost) LimitsHostTools() bool { return false }

// TestCodexOpenChatStartsTheTurnTheRuntimeOffers: the runtime decides which
// messages may start a turn in an open chat whose program keeps its own
// tools, and offers a wake only for those. The chat starts a turn for the
// wake it is offered and asks the person nothing of its own.
func TestCodexOpenChatStartsTheTurnTheRuntimeOffers(t *testing.T) {
	shortenAgentTiming(t)
	host := &wakingHost{}
	rt, _, deliver, waitObserved := openHostChatWith(t, openToolsHost{host})
	rt.set(func(r *chaosRuntime) { r.peerFrom, r.peerTo = "peer-app", "example-integration" })
	deliver()
	waitObserved()
	rt.mu.Lock()
	asks, blocked := rt.fullToolsAsks, slices.Clone(rt.wakeBlocked)
	rt.mu.Unlock()
	if host.count() != 1 || asks != 0 || len(blocked) != 0 {
		t.Fatalf("offered wake: turns %d, asks %d, blocked %v", host.count(), asks, blocked)
	}
}
