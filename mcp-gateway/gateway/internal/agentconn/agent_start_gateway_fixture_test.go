package agentconn

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/diagnostic"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-identity/listen"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// Compiled only into the native source fixture. It supplies an explicit trusted
// test server and runs the same admitted gateway/presence owners as main.
func TestAgentStartGatewayFixture(t *testing.T) {
	raw := os.Getenv("OA_RECEIVER_START_GATEWAY_FIXTURE")
	if raw == "" {
		return
	}
	// The protocol owns standard output: the fixture leaves with its own
	// exit code before the test framework writes its result there.
	defer protocolFixtureExit(t)
	var cfg struct {
		Endpoint, State, Application, Context string
		Server                                listen.ServerExpectation
		MessagesOnly                          bool
		ManualPresenceRenewal                 bool
		// ChatServer serves through the dedicated chat server main uses
		// (runNativeMCPServerTransport): the host binds the chat with its
		// chat start or a call's thread, and the chat's receiving inbox
		// opens. Wakes start turns in a stand-in host.
		ChatServer bool
		// PlugWithoutOpenTurns serves the plug with a host that runs no turns
		// for open chats, as the OpenCode plug: an idle chat is woken through
		// the wake ticket its adapter reserves.
		PlugWithoutOpenTurns bool
	}
	if json.Unmarshal([]byte(raw), &cfg) != nil || cfg.Endpoint == "" || cfg.State == "" {
		fixtureFatal(t, "fixture configuration")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if cfg.ChatServer {
		// The chat receiver keeps its wake ledger in the helper's lifecycle
		// record, as main installs it.
		program, err := os.Executable()
		if err != nil {
			fixtureFatal(t, err)
		}
		record := diagnostic.New(ctx, cfg.State, program)
		if record == nil {
			fixtureFatal(t, "lifecycle record unavailable")
		}
		defer record.Close()
		ctx = diagnostic.With(ctx, record)
	}
	machine := client.NewVerified(cfg.Endpoint, cfg.Server)
	base, err := gateway.NewOA(machine, cfg.State)
	if err != nil {
		fixtureFatal(t, err)
	}
	status := &messagesInboxStatus{admission: newAgentToolAdmission()}
	messages, err := newMessagesBackendWithStatus(base, machine, cfg.Application, "", cfg.Context, status)
	if err != nil {
		fixtureFatal(t, err)
	}
	// A plug's chats are its calls' threads. The plug is hosted before its
	// presence starts, as ServeHostChatOn does: the presence reads the
	// hosted agent when it opens the context.
	plug := cfg.ChatServer && agentFor(cfg.Application) == nil
	var plugHost HostChat = fixtureHost{}
	if cfg.PlugWithoutOpenTurns {
		plugHost = fixtureIdleHost{}
	}
	if cfg.Application == "oa-claude-integration" {
		plugHost = fixtureClaudeHost{}
	}
	if plug {
		hosted.Store(&hostedAgent{application: cfg.Application, agent: agentValue{serve: hostChatServe(plugHost), personTurn: true, statesTurnStart: hostStatesTurnStart(plugHost)}})
	}
	var ticks chan time.Time
	if cfg.ManualPresenceRenewal {
		ticks = make(chan time.Time, 1)
	}
	err = serveAgentConnection(ctx, func(ctx context.Context) {
		superviseAgentPresence(ctx, func(ctx context.Context, ready func(string), readmit bool, stop func()) error {
			return runNativeAgentPresenceAttemptWithTicks(ctx, machine, cfg.Application, cfg.Context, ready, status, readmit, ticks, stop)
		}, status, time.After, time.Now)
	}, messages, func(ctx context.Context, b gateway.Backend) error {
		server, err := newGatewayServer(ctx, b, cfg.MessagesOnly, false)
		if err != nil {
			return err
		}
		if ticks != nil {
			server.AddTool(&mcp.Tool{
				Name:        "fixture_renew_presence",
				Description: "Queue a renewal tick in this disposable test fixture.",
				InputSchema: map[string]any{"type": "object", "additionalProperties": false},
			}, func(ctx context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				select {
				case ticks <- time.Now():
					return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "renewal queued"}}}, nil
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			})
		}
		if cfg.MessagesOnly {
			// The actual owned vendor child reaches this admitted native server.
			// Inspect its real MCP catalogue, beyond the vendor argv approval list.
			st, ct := mcp.NewInMemoryTransports()
			ss, err := server.Connect(ctx, st, nil)
			if err != nil {
				return err
			}
			client := mcp.NewClient(&mcp.Implementation{Name: "owned-catalogue-fixture", Version: "1"}, nil)
			cs, err := client.Connect(ctx, ct, nil)
			if err != nil {
				ss.Close()
				return err
			}
			tools, err := cs.ListTools(ctx, nil)
			if err != nil {
				fixtureFatal(t, err)
			}
			names := []string{}
			for _, tool := range tools.Tools {
				names = append(names, tool.Name)
			}
			want := gateway.MessagesReceiverToolNames()
			sort.Strings(names)
			sort.Strings(want)
			if !reflect.DeepEqual(names, want) {
				fixtureFatalf(t, "actual owned child catalogue: %v", names)
			}
			for _, name := range []string{gateway.ToolComplete, gateway.ToolApplications} {
				out, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: map[string]any{}})
				if err == nil && !out.IsError {
					fixtureFatalf(t, "unrelated child tool available: %s", name)
				}
			}
			cs.Close()
			ss.Close()
		}
		if plug {
			// Each turn the plug starts is one line on stderr, so a journey
			// test counts the wakes the chat received.
			return runNativeMCPServerTransport(ctx, server, b, cfg.State, &mcp.StdioTransport{MaxLineLength: 1 << 20})
		}
		if cfg.ChatServer {
			return runNativeMCPServerTransport(ctx, server, b, cfg.State, &mcp.StdioTransport{MaxLineLength: 1 << 20})
		}
		return server.Run(ctx, &mcp.StdioTransport{MaxLineLength: 1 << 20})
	})
	if err != nil && ctx.Err() == nil {
		fixtureFatal(t, err)
	}
}

// fixtureFatal ends a protocol fixture: its reason goes to standard error,
// which the parent test keeps, and never to standard output.
func fixtureFatal(t *testing.T, v ...any) {
	t.Helper()
	//unchecked: standard error is the fixture's only report
	_, _ = fmt.Fprintln(os.Stderr, v...)
	t.FailNow()
}

func fixtureFatalf(t *testing.T, format string, v ...any) {
	t.Helper()
	fixtureFatal(t, fmt.Sprintf(format, v...))
}

// protocolFixtureExit leaves the fixture process with its outcome, so the
// test framework writes no result line onto the protocol's output.
func protocolFixtureExit(t *testing.T) {
	if t.Failed() {
		os.Exit(1)
	}
	os.Exit(0)
}

// fixtureHost is the stand-in plug program of the gateway fixture: a call's
// "threadId" metadata names its chat, and each turn it starts is one line on
// stderr.
type fixtureHost struct{}

func (fixtureHost) ChatOf(_ context.Context, meta []byte) (wire.ChatBinding, error) {
	var m struct {
		Thread string `json:"threadId"`
		Title  string `json:"chatTitle"`
	}
	if json.Unmarshal(meta, &m) != nil || m.Thread == "" {
		return wire.ChatBinding{}, errors.New("the call names no thread")
	}
	return wire.ChatBinding{ChatID: m.Thread, ChatTitle: m.Title}, nil
}

func (fixtureHost) StartsOpenTurns() bool { return true }

func (fixtureHost) StartTurn(context.Context, string, string, string, WakeIssued) (bool, error) {
	fmt.Fprintln(os.Stderr, "OA_FIXTURE_CODEX_QUEUED")
	return true, nil
}

// fixtureIdleHost is fixtureHost without turns of its own: it reads the chat
// from the call's metadata and leaves idle chats to the adapter's wake.
type fixtureIdleHost struct{}

func (fixtureIdleHost) ChatOf(ctx context.Context, meta []byte) (wire.ChatBinding, error) {
	return fixtureHost{}.ChatOf(ctx, meta)
}

func (fixtureHost) ChatLifecycle() bool { return true }

func (fixtureIdleHost) ChatLifecycle() bool { return true }

// fixtureClaudeHost is the stand-in of the Claude plug's Host: its chat is
// the one CLAUDE_CODE_SESSION_ID names, launched in the working folder, as
// the Claude Host's ChatOf reads it, and it runs no turns for open chats.
// Claude's Mod calls oa_chat_start without metadata.
type fixtureClaudeHost struct{}

func (fixtureClaudeHost) ChatOf(_ context.Context, meta []byte) (wire.ChatBinding, error) {
	session := os.Getenv("CLAUDE_CODE_SESSION_ID")
	if session == "" {
		return wire.ChatBinding{}, errors.New("Claude Code named no session")
	}
	var m map[string]any
	//unchecked: a call without metadata has no title
	_ = json.Unmarshal(meta, &m)
	title, _ := m["openabstractions/chat_title"].(string)
	chat := wire.ChatBinding{ChatID: session, ChatTitle: title}
	if cwd, err := os.Getwd(); err == nil && filepath.IsAbs(cwd) {
		origin := wire.ChatOriginCli
		if strings.Contains(os.Getenv("CLAUDE_CODE_ENTRYPOINT"), "desktop") {
			origin = wire.ChatOriginDesktop
		}
		chat.Launch = &wire.ChatLaunch{Session: session, Origin: origin, Cwd: cwd, Mode: wire.ChatModeDefault}
	}
	return chat, nil
}

func (fixtureClaudeHost) ChatLifecycle() bool { return true }

// StatesTurnStart: the Claude plug's Panel manifest states each turn's start.
func (fixtureClaudeHost) StatesTurnStart() bool { return true }
