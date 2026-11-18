package handover

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A successor that arrives 40 seconds of the test clock after its launch,
// long after the caller stopped waiting, still takes the chat. Until it
// arrives the old helper answers the host, and each host request reaches
// exactly one of the two.
func TestLateSuccessorStillTakesTheChat(t *testing.T) {
	ctx := testCaller(t)
	fromHost, toHelper := io.Pipe()
	childIn, toChild := io.Pipe()
	fromChild, toParent := io.Pipe()
	t.Cleanup(func() {
		_ = toHelper.Close()
		_ = toChild.Close()
		_ = toParent.Close()
	})
	var clockMu sync.Mutex
	clock := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	advance := func(d time.Duration) {
		clockMu.Lock()
		clock = clock.Add(d)
		clockMu.Unlock()
	}
	launched := make(chan struct{})
	var stops atomic.Int32
	opts := testOptions()
	opts.Launch = func(context.Context) (*Successor, error) {
		close(launched)
		return &Successor{In: toChild, Out: fromChild, Exited: make(chan struct{}), Stop: func() { stops.Add(1) }}, nil
	}
	s := New(fromHost, io.Discard, opts)
	s.now = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return clock
	}
	local := make(chan RPC, 4)
	go func() {
		lines := bufio.NewScanner(s.localIn)
		for lines.Scan() {
			var frame RPC
			if json.Unmarshal(lines.Bytes(), &frame) == nil {
				local <- frame
			}
		}
	}()
	t.Cleanup(func() { _ = s.localIn.Close() })
	child := make(chan RPC, 8)
	go func() {
		lines := bufio.NewScanner(childIn)
		for lines.Scan() {
			var frame RPC
			if json.Unmarshal(lines.Bytes(), &frame) == nil {
				child <- frame
			}
		}
	}()
	writeHost := func(frame string) {
		t.Helper()
		written := make(chan error, 1)
		go func() { _, err := io.WriteString(toHelper, frame+"\n"); written <- err }()
		select {
		case err := <-written:
			if err != nil {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal("the host's line was not taken")
		}
	}
	receive := func(from chan RPC, what string) RPC {
		t.Helper()
		select {
		case frame := <-from:
			return frame
		case <-ctx.Done():
			t.Fatalf("%s never arrived", what)
			return RPC{}
		}
	}
	// The chat's start, answered observed by the old helper, is the binding
	// the successor receives.
	writeHost(`{"jsonrpc":"2.0","id":41,"method":"tools/call","params":{"name":"` + testStartTool + `","arguments":{}}}`)
	receive(local, "the chat's start")
	s.observeLocal(resultLine(41, &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: `{"outcome":"observed"}`}}}))

	caller, stopWaiting := context.WithCancel(ctx)
	waited := make(chan error, 1)
	go func() { waited <- s.HandOver(caller) }()
	select {
	case <-launched:
	case <-ctx.Done():
		t.Fatal("the successor was never launched")
	}
	ping := receive(child, "the replayed ping")
	if ping.Method != "ping" {
		t.Fatalf("the successor first received %q, want ping", ping.Method)
	}
	// The caller's own wait ends while the successor has not arrived.
	stopWaiting()
	if err := <-waited; !errors.Is(err, context.Canceled) {
		t.Fatalf("the caller's wait ended with %v, want its own cancellation", err)
	}
	advance(40 * time.Second)
	// Meanwhile the old helper serves the person's chat.
	writeHost(`{"jsonrpc":"2.0","id":50,"method":"tools/call","params":{"name":"oa_messages_read","arguments":{}}}`)
	if got := receive(local, "the call made while the successor was on its way"); string(got.ID) != "50" {
		t.Fatalf("the old helper received %s, want request 50", got.ID)
	}
	if s.HandedOver() || stops.Load() != 0 {
		t.Fatalf("the hand-over ended before the successor arrived: handed over %v, stops %d", s.HandedOver(), stops.Load())
	}
	// The successor arrives: it answers the ping and binds the chat.
	reply := func(id json.RawMessage, result string) {
		t.Helper()
		if _, err := io.WriteString(toParent, `{"jsonrpc":"2.0","id":`+string(id)+`,"result":`+result+"}\n"); err != nil {
			t.Fatal(err)
		}
	}
	reply(ping.ID, `{}`)
	start := receive(child, "the replayed chat start")
	var call callParams
	if start.Method != "tools/call" || json.Unmarshal(start.Params, &call) != nil || call.Name != testStartTool {
		t.Fatalf("the successor received %s %s, want the chat's start", start.Method, start.Params)
	}
	reply(start.ID, `{"content":[{"type":"text","text":"{\"outcome\":\"observed\"}"}]}`)
	select {
	case <-s.Transferred():
	case <-ctx.Done():
		t.Fatal("the late successor did not take the chat")
	}
	writeHost(`{"jsonrpc":"2.0","id":51,"method":"tools/call","params":{"name":"oa_messages_read","arguments":{}}}`)
	for {
		got := receive(child, "the call made after the hand-over")
		if got.Method == "" {
			continue
		}
		if string(got.ID) == "50" {
			t.Fatal("the successor received the request the old helper answers")
		}
		if string(got.ID) == "51" {
			break
		}
	}
	select {
	case got := <-local:
		t.Fatalf("the old helper received %s %s after the hand-over", got.Method, got.ID)
	default:
	}
	if stops.Load() != 0 {
		t.Fatal("the successor that took the chat was stopped")
	}
}

// runningAttempt is the hand-over that runs now, or nil.
func (s *Relay) runningAttempt() *transferAttempt {
	s.attemptMu.Lock()
	defer s.attemptMu.Unlock()
	return s.attempt
}
