package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"testing"
)

func TestOpenCodeHeadersWatchOptInStaysWithOneRelay(t *testing.T) {
	const watchKey = "123456789012345678901234567890ab"
	const adapterKey = "123456789012345678901234567890cd"
	host := &bytes.Buffer{}
	s := &agentStdio{hostOut: host, starts: map[string]json.RawMessage{}}
	s.recordHost(agentRPC{
		ID: json.RawMessage("1"), Method: "tools/call",
		Params: json.RawMessage(`{"name":"oa_opencode_session_start","arguments":{"headers_watch":{"watch":"` + watchKey + `","adapter_key":"` + adapterKey + `"}}}`),
	})
	if len(s.starts) != 0 {
		t.Fatal("private opt-in entered the handover replay")
	}
	s.recordHost(agentRPC{
		ID: json.RawMessage("2"), Method: "tools/call",
		Params: json.RawMessage(`{"name":"oa_opencode_session_start","arguments":{}}`),
	})
	if len(s.starts) != 1 {
		t.Fatal("ordinary binding no longer enters handover replay")
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	s.headersWatch = &openCodeHeadersWatch{key: watchKey, stop: stop}
	s.stopOpenCodeHeaders(adapterKey)
	if ctx.Err() != nil || s.headersWatch == nil {
		t.Fatal("an old occurrence stopped the current watch")
	}
	s.outMu.Lock()
	s.writeHeadersHintLocked(watchKey, "changed")
	s.endHeadersWatchLocked("transferred")
	s.endHeadersWatchLocked("ended")
	s.outMu.Unlock()
	if ctx.Err() == nil || s.headersWatch != nil {
		t.Fatal("relay transfer left a live watch owner")
	}
	lines := bytes.Split(bytes.TrimSpace(host.Bytes()), []byte("\n"))
	if len(lines) != 2 || bytes.Contains(host.Bytes(), []byte(adapterKey)) {
		t.Fatal("relay sent an extra frame or exposed the adapter key")
	}
	for i, want := range []string{"changed", "transferred"} {
		var line agentRPC
		var fields map[string]string
		if json.Unmarshal(lines[i], &line) != nil || line.Method != openCodeHeadersMethod || len(line.ID) != 0 ||
			json.Unmarshal(line.Params, &fields) != nil || len(fields) != 2 || fields["watch"] != watchKey || fields["state"] != want {
			t.Fatalf("wrong hint on line %d", i)
		}
	}
}

func TestOpenCodeTransferHintAllowsImmediateSuccessorRebind(t *testing.T) {
	const watchKey = "123456789012345678901234567890ab"
	const call = `{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"oa_opencode_session_start","arguments":{}}}`
	ctx := testCaller(t)
	fromHost, toRelay := io.Pipe()
	hostOut, relayOut := net.Pipe()
	successor, successorPeer := net.Pipe()
	for _, closer := range []io.Closer{fromHost, toRelay, hostOut, relayOut, successor, successorPeer} {
		t.Cleanup(func() { _ = closer.Close() })
	}
	until, _ := ctx.Deadline()
	if err := hostOut.SetDeadline(until); err != nil {
		t.Fatal(err)
	}
	if err := successorPeer.SetDeadline(until); err != nil {
		t.Fatal(err)
	}
	s := newAgentStdio(fromHost, relayOut, nil, func(context.Context) (*agentSuccessor, error) {
		return &agentSuccessor{in: successor, out: successor}, nil
	})
	s.recordHost(agentRPC{Method: "notifications/initialized"})
	watch, stop := context.WithCancel(ctx)
	defer stop()
	s.headersWatch = &openCodeHeadersWatch{key: watchKey, stop: stop}
	done := make(chan error, 1)
	go func() { done <- s.handOver(ctx) }()
	out := bufio.NewReader(hostOut)
	hint, err := readAgentLine(out)
	var frame agentRPC
	var fields map[string]string
	if err != nil || json.Unmarshal(hint, &frame) != nil || frame.Method != openCodeHeadersMethod ||
		json.Unmarshal(frame.Params, &fields) != nil || fields["state"] != "transferred" || fields["watch"] != watchKey || watch.Err() == nil {
		t.Fatalf("the old watch was not retired before its transfer hint: %s (%v)", hint, err)
	}
	// Read the hint while the following tool reset write is held by net.Pipe.
	// The handover has committed but cannot yet release routeMu or return.
	if !s.switching.Load() || !s.routeMoved.Load() {
		t.Fatal("the observable transfer hint still rejects the immediate host rebind")
	}
	sent := make(chan error, 1)
	go func() { _, err := io.WriteString(toRelay, call+"\n"); sent <- err }()
	reset, err := readAgentLine(out)
	if err != nil || string(bytes.TrimSpace(reset)) != agentToolsChanged {
		t.Fatalf("successor tool reset did not follow the transfer hint: %s (%v)", reset, err)
	}
	got, err := readAgentLine(bufio.NewReader(successorPeer))
	if err != nil || string(bytes.TrimSpace(got)) != call {
		t.Fatalf("the successor did not receive the immediate rebind: %s (%v)", got, err)
	}
	select {
	case err := <-sent:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("host rebind write did not finish")
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("handover did not finish")
	}
}
