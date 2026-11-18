package agentconn

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/diagnostic"
	"os"
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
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
		ColdBinding, ColdCwdKey, ColdContext  string
		// ChatServer serves through the dedicated chat server main uses
		// (runNativeMCPServerTransport): the host binds the chat with its
		// session-start call or chat environment, and the chat's receiving
		// inbox opens. Codex wakes queue to a stand-in CLI.
		ChatServer bool
	}
	if json.Unmarshal([]byte(raw), &cfg) != nil || cfg.Endpoint == "" || cfg.State == "" {
		fixtureFatal(t, "fixture configuration")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	cold, err := parseClaudeColdBinding(cfg.ColdBinding, cfg.ColdCwdKey, cfg.ColdContext, cfg.ColdBinding != "")
	if err != nil {
		fixtureFatal(t, err)
	}
	if cold != nil {
		ctx = context.WithValue(ctx, claudeColdBindingKey{}, cold)
		cfg.Context, err = agentContext("")
		if err != nil {
			fixtureFatal(t, err)
		}
	}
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
	var ticks chan time.Time
	if cfg.ManualPresenceRenewal {
		ticks = make(chan time.Time, 1)
	}
	err = serveAgentConnection(ctx, func(ctx context.Context) {
		superviseAgentPresence(ctx, func(ctx context.Context, ready func(string), readmit bool, stop func()) error {
			return runNativeAgentPresenceAttemptWithTicks(ctx, machine, cfg.Application, cfg.Context, ready, status, readmit, ticks, stop)
		}, status, time.After, time.Now)
	}, messages, func(ctx context.Context, b gateway.Backend) error {
		server, err := newGatewayServer(b, cfg.MessagesOnly, cold != nil)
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
		if cold != nil {
			return runNativeMCPServerTransport(ctx, server, b, cfg.State, nil, nil, &mcp.StdioTransport{MaxLineLength: 1 << 20})
		}
		if cfg.ChatServer {
			// Each queued pointer is one line on stderr, so a journey test
			// counts the wakes the chat received.
			queued := func(context.Context, string, string, []string) (cliResult, error) {
				fmt.Fprintln(os.Stderr, "OA_FIXTURE_CODEX_QUEUED")
				return cliResult{}, nil
			}
			return runNativeMCPServerTransport(ctx, server, b, cfg.State, queued, func(context.Context, func(context.Context, string) ([]byte, error)) (codexReceiverCLI, func() error, error) {
				return chaosCLI{}, func() error { return nil }, nil
			}, &mcp.StdioTransport{MaxLineLength: 1 << 20})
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
