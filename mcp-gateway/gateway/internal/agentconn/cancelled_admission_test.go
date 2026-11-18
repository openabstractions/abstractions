package agentconn

import (
	"context"
	"errors"
	chatpresence "github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/presence"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

func cancelledConfirmedAdmission() *agentToolAdmission {
	a := confirmedAdmission(time.Now().Add(testLease))
	a.Supervise()
	return a
}

func TestAwaitAdmissionCancelledContextReturnsFalse(t *testing.T) {
	a := cancelledConfirmedAdmission()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	done := make(chan bool, 1)
	go func() { done <- a.Await(ctx, time.Now().Add(time.Minute)) }()
	select {
	case ok := <-done:
		if ok {
			t.Fatal("awaitAdmission returned true for a cancelled context")
		}
	case <-time.After(time.Second):
		t.Fatal("awaitAdmission did not return within 1s")
	}
}

func TestChatBodyBackendCancelledContextReturnsFalse(t *testing.T) {
	receiver := &messagesBackend{status: &messagesInboxStatus{admission: cancelledConfirmedAdmission()}}
	b := &messagesBackend{requireChat: true, chatReceiver: receiver}
	ctx, cancel := context.WithCancel(context.WithValue(context.Background(), agentAdmissionUntilKey{}, time.Now().Add(time.Minute)))
	cancel()
	done := make(chan bool, 1)
	go func() { _, ok := b.chatBodyBackend(ctx); done <- ok }()
	select {
	case ok := <-done:
		if ok {
			t.Fatal("chatBodyBackend returned true for a cancelled context")
		}
	case <-time.After(time.Second):
		t.Fatal("chatBodyBackend did not return within 1s")
	}
}

// Review r3b, 2026-12-06: with the runtime down, a tool call whose client
// sent no deadline waited for admission until the client went away, hours
// for Claude Code, and kept the presence owner retrying every second. The
// wait follows the gateway's waiting rule: the call's wait_ms when given,
// else the default follow time, then the reconnecting answer.
func TestToolAdmissionWaitFollowsTheGatewayWaitingRule(t *testing.T) {
	saved := agentToolAdmissionWait
	t.Cleanup(func() { agentToolAdmissionWait = saved })
	// The product's rule: no wait_ms waits the default follow time, never
	// past the call's own deadline.
	agentToolAdmissionWait = 0
	open := context.Background()
	if _, until := agentAdmissionUntil(open); until.IsZero() || time.Until(until) > gateway.AdmissionWait(open, 0) {
		t.Fatal("a call without wait_ms or deadline got no follow-time bound", until)
	}
	deadline := time.Now().Add(gateway.AdmissionWait(open, 0) / 2)
	bounded, stop := context.WithDeadline(open, deadline)
	defer stop()
	if _, until := agentAdmissionUntil(bounded); !until.Equal(deadline) {
		t.Fatal("a call's own deadline did not end its wait", until)
	}

	// The runtime is down: nothing re-admits the connection. A completion
	// call carries no deadline of its own and sets no wait_ms.
	agentToolAdmissionWait = 300 * time.Millisecond
	a := confirmedAdmission(time.Now().Add(testLease))
	a.Supervise()
	a.SetReady(false)
	a.NoteLoss(errors.New("runtime down"), time.Now())
	b := &messagesBackend{instance: "original", contextName: "original-context", status: &messagesInboxStatus{admission: a}, native: func(context.Context) (nativeMessages, error) {
		return nil, errors.New("runtime down")
	}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	st, ct := mcp.NewInMemoryTransports()
	server, err := gateway.NewServer(b).Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	client, err := mcp.NewClient(&mcp.Implementation{Name: "fixture", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	answered := make(chan *mcp.CallToolResult, 1)
	started := time.Now()
	go func() {
		out, err := client.CallTool(ctx, &mcp.CallToolParams{Name: gateway.ToolComplete, Arguments: map[string]any{}})
		if err != nil {
			out = nil
		}
		answered <- out
	}()
	var out *mcp.CallToolResult
	select {
	case out = <-answered:
	case <-time.After(testBound(t)):
		t.Fatal("a call without wait_ms waited past the default follow time")
	}
	if out == nil {
		t.Fatal("the call ended without an answer")
	}
	state, _ := out.StructuredContent.(map[string]any)
	if !out.IsError || state["outcome"] != "unavailable" || state["state"] != chatpresence.Reconnecting {
		t.Fatalf("the call's answer after the follow time: %+v", out)
	}
	if took := time.Since(started); took < agentToolAdmissionWait {
		t.Fatal("the call answered before its follow time", took)
	}
	// The waiter left: the presence owner's retries return to their cadence.
	if a.RetryDelay(agentPresenceRenewal) != agentPresenceRenewal {
		t.Fatal("the presence owner kept its fast retries after the call answered")
	}
}
