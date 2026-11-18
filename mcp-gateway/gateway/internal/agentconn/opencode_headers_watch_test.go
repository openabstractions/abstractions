package agentconn

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/handover"
	"io"
	"net"
	"testing"
)

func TestOpenCodeHeadersWatchOptInStaysWithOneRelay(t *testing.T) {
	const watchKey = "123456789012345678901234567890ab"
	const adapterKey = "123456789012345678901234567890cd"
	host := &bytes.Buffer{}
	s := newAgentStdio(eofReader{}, host, nil, nil, nil)
	optIn := json.RawMessage(`{"headers_watch":{"watch":"` + watchKey + `","adapter_key":"` + adapterKey + `"}}`)
	if !agentPrivateStart(ToolChatStart, optIn) || !plugPrivateStart("oa_opencode_session_start", optIn) {
		t.Fatal("private opt-in entered the handover replay")
	}
	if agentPrivateStart(ToolChatStart, json.RawMessage(`{}`)) || plugPrivateStart("oa_opencode_session_start", json.RawMessage(`{}`)) {
		t.Fatal("ordinary binding no longer enters handover replay")
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	s.headersWatch = &headersWatch{key: watchKey, stop: stop}
	s.stopHeadersWatch(adapterKey)
	if ctx.Err() != nil || s.headersWatch == nil {
		t.Fatal("an old occurrence stopped the current watch")
	}
	s.LockOutput()
	writeHeadersHint(s.HostOut(), watchKey, "changed")
	s.endHeadersWatchLocked("transferred")
	s.endHeadersWatchLocked("ended")
	s.UnlockOutput()
	if ctx.Err() == nil || s.headersWatch != nil {
		t.Fatal("relay transfer left a live watch owner")
	}
	lines := bytes.Split(bytes.TrimSpace(host.Bytes()), []byte("\n"))
	if len(lines) != 2 || bytes.Contains(host.Bytes(), []byte(adapterKey)) {
		t.Fatal("relay sent an extra frame or exposed the adapter key")
	}
	for i, want := range []string{"changed", "transferred"} {
		var line handover.RPC
		var fields map[string]string
		if json.Unmarshal(lines[i], &line) != nil || line.Method != headersMethod || len(line.ID) != 0 ||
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
	s := newAgentStdio(fromHost, relayOut, nil, func(context.Context) (*handover.Successor, error) {
		return &handover.Successor{In: successor, Out: successor}, nil
	}, nil)
	// The host's first line reaches the local server, which the relay
	// records before passing it on.
	local := bufio.NewReader(s.Transport().Reader)
	go func() { _, _ = io.WriteString(toRelay, `{"jsonrpc":"2.0","method":"notifications/initialized"}`+"\n") }()
	if _, err := local.ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	watch, stop := context.WithCancel(ctx)
	defer stop()
	s.headersWatch = &headersWatch{key: watchKey, stop: stop}
	// The successor answers the hand-over's ping before the switch.
	peer := bufio.NewReader(successorPeer)
	answered := make(chan error, 1)
	go func() {
		var ping handover.RPC
		line, err := peer.ReadBytes('\n')
		if err == nil {
			err = json.Unmarshal(line, &ping)
		}
		if err == nil {
			_, err = fmt.Fprintf(successorPeer, "{\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":{}}\n", ping.ID)
		}
		answered <- err
	}()
	done := make(chan error, 1)
	go func() { done <- s.HandOver(ctx) }()
	select {
	case err := <-answered:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("the hand-over did not ask the successor whether it answers")
	}
	out := bufio.NewReader(hostOut)
	hint, err := out.ReadBytes('\n')
	var frame handover.RPC
	var fields map[string]string
	if err != nil || json.Unmarshal(hint, &frame) != nil || frame.Method != headersMethod ||
		json.Unmarshal(frame.Params, &fields) != nil || fields["state"] != "transferred" || fields["watch"] != watchKey || watch.Err() == nil {
		t.Fatalf("the old watch was not retired before its transfer hint: %s (%v)", hint, err)
	}
	// Read the hint while the following tool reset write is held by net.Pipe.
	// The handover has committed but cannot yet release routeMu or return.
	if !s.Moved() {
		t.Fatal("the observable transfer hint still rejects the immediate host rebind")
	}
	sent := make(chan error, 1)
	go func() { _, err := io.WriteString(toRelay, call+"\n"); sent <- err }()
	reset, err := out.ReadBytes('\n')
	if err != nil || string(bytes.TrimSpace(reset)) != `{"jsonrpc":"2.0","method":"notifications/tools/list_changed"}` {
		t.Fatalf("successor tool reset did not follow the transfer hint: %s (%v)", reset, err)
	}
	got, err := peer.ReadBytes('\n')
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
