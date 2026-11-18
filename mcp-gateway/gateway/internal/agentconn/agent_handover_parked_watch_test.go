package agentconn

import (
	"context"
	"encoding/json"
	"io"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	facade "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/handover"
)

// A long oa_messages_watch parked on the host's connection, served through
// newAgentStdio's relay, ends when the helper hands the connection to its
// successor: the handover joins the parked native call, the host gets the
// watch's unavailable answer, and the host's next call reaches the
// successor.
func TestHandoverThroughTheRelayEndsAParkedWatch(t *testing.T) {
	shortenAgentTiming(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	b, _, _ := parkedWatchFixture()
	// Through the server, a long watch's budget follows its wait_ms: the
	// parked native call may carry that deadline, never a shorter one.
	headers := &relayParkedHeaders{started: make(chan time.Duration, 1), closed: make(chan struct{})}
	b.headerSessions = func(_, _ context.Context) (headersSession, error) { return headers, nil }
	// The host's calls pass the helper's native admission.
	native := newChaosRuntime()
	presence, err := native.Announce(ctx, facade.ApplicationPresence{Application: "oa-claude-integration", LeaseMs: codexHeadersTestAdmission.Milliseconds(), Contexts: []facade.ApplicationContext{{Name: "source"}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := native.InboxOpenChat(presence.Instance, "source", "", wire.ChatBinding{}); err != nil {
		t.Fatal(err)
	}
	b.application, b.instance, b.contextName = "oa-claude-integration", presence.Instance, "source"
	b.native = func(context.Context) (nativeMessages, error) { return native, nil }
	b.status.setInstance(presence.Instance)
	configureInertChatPresence(b, native)
	fromHost, toHelper := io.Pipe()
	fromHelper, toHost := io.Pipe()
	fresh, folder := newChatSendRuntime(), t.TempDir()
	launched := make(chan struct{}, 1)
	launch := func(context.Context) (*handover.Successor, error) {
		localIn, successorIn := io.Pipe()
		successorOut, localOut := io.Pipe()
		run, stop := context.WithCancel(ctx)
		served := serveHandoverComposition(t, folder, "oa-claude-integration", run, fresh, 1, handover.Guarded(localIn, localOut, nil), func() { _ = localOut.Close() })
		t.Cleanup(func() {
			stop()
			_ = successorIn.Close()
			select {
			case <-served:
			case <-time.After(testBound(t)):
				t.Error("successor did not join")
			}
		})
		launched <- struct{}{}
		return &handover.Successor{In: successorIn, Out: successorOut, Stop: stop}, nil
	}
	stdio := newAgentStdio(fromHost, toHost, nil, launch, nil)
	server := gateway.NewServer(b)
	done := make(chan error, 1)
	go func() {
		done <- server.Run(withAgentStdio(ctx, stdio), stdio.Transport())
		_ = toHost.Close()
	}()
	defer func() {
		cancel()
		_ = fromHost.Close()
		_ = toHelper.Close()
		_ = fromHelper.Close()
		_ = toHost.Close()
		select {
		case <-done:
		case <-time.After(testBound(t)):
			t.Error("the helper's MCP server did not join")
		}
	}()
	short, finish := context.WithTimeout(ctx, testBound(t))
	defer finish()
	client, err := mcp.NewClient(&mcp.Implementation{Name: "test Claude host", Version: "1"}, nil).Connect(short, &mcp.IOTransport{Reader: fromHelper, Writer: toHelper}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	watched := make(chan map[string]any, 1)
	go func() {
		value := map[string]any{}
		out, err := client.CallTool(short, &mcp.CallToolParams{Name: gateway.ToolMessagesWatch, Arguments: map[string]any{"revision": parkedRevision("r1", gateway.WatchMetadata{}), "wait_ms": maxWatchWaitMs}})
		if err != nil || len(out.Content) != 1 || json.Unmarshal([]byte(out.Content[0].(*mcp.TextContent).Text), &value) != nil {
			value["error"] = err
		}
		watched <- value
	}()
	select {
	case left := <-headers.started:
		if left < time.Duration(maxWatchWaitMs)*time.Millisecond/2 {
			t.Fatalf("the parked native call ends in %s, before the watch's wait", left)
		}
	case value := <-watched:
		t.Fatal("the long watch answered before the handover", value)
	case <-short.Done():
		t.Fatal("the long watch did not park")
	}
	if err := stdio.HandOver(short); err != nil {
		t.Fatal(err)
	}
	select {
	case <-headers.closed:
	default:
		t.Fatal("the handover returned before joining the parked native call")
	}
	select {
	case value := <-watched:
		if value["outcome"] != "unavailable" {
			t.Fatal("the parked watch after the handover answered", value)
		}
	case <-short.Done():
		t.Fatal("the host got no answer to its parked watch")
	}
	select {
	case <-launched:
	default:
		t.Fatal("no successor was launched")
	}
	out, err := client.CallTool(short, &mcp.CallToolParams{Name: gateway.ToolMessagesSend, Arguments: map[string]any{
		"to": "app:receiver", "context": "target", "kind": "note", "subject": "handover", "body": "inert fixture",
		"idempotency_key": "after-parked-watch", "expires_unix_ms": time.Now().Add(sendExpiry).UnixMilli()}})
	if err != nil || out == nil {
		t.Fatal("the host's call after the handover", out, err)
	}
	if !stdio.HandedOver() || fresh.actions.Load() == 0 {
		t.Fatal("the successor did not serve the host's call after the handover")
	}
}

// relayParkedHeaders is a native headers session whose parked wait reports
// how long its context has left, or the whole wait when it has no deadline.
type relayParkedHeaders struct {
	started chan time.Duration
	closed  chan struct{}
}

func (*relayParkedHeaders) parkedBinding() error { return nil }

func (*relayParkedHeaders) wait(context.Context, string, string, int64) (wire.Page, error) {
	return wire.Page{Outcome: wire.OutcomePage, Revision: "r1"}, nil
}

func (s *relayParkedHeaders) waitHeaders(ctx context.Context, _ string, _ wire.Page, _ int64) (wire.Page, bool, error) {
	left := time.Duration(maxWatchWaitMs) * time.Millisecond
	if deadline, ok := ctx.Deadline(); ok {
		left = time.Until(deadline)
	}
	s.started <- left
	<-ctx.Done()
	return wire.Page{}, true, ctx.Err()
}

func (s *relayParkedHeaders) Close() error {
	close(s.closed)
	return nil
}

// sendExpiry is the expiry the test send carries; no test waits on it.
const sendExpiry = time.Minute
