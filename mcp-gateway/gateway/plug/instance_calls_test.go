package plug

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	"github.com/openabstractions/abstraction-identity/listen"
)

// slowHost's Program blocks until its context ends, as a host read that
// runs a program which does not answer.
type slowHost struct {
	turnHost
	reads   atomic.Int32
	entered chan struct{}
	ended   chan struct{}
	once    sync.Once
}

func (h *slowHost) Program(ctx context.Context) (Program, error) {
	h.reads.Add(1)
	h.once.Do(func() { close(h.entered) })
	<-ctx.Done()
	close(h.ended)
	return Program{}, ctx.Err()
}

// A connection read blocked in the host holds no other call: app_contexts
// answers while it waits, a second app_read shares the first one's host
// read, and the runtime's notifications/cancelled ends the host read and
// answers both reads at once.
func TestCallsAnswerBesideABlockedHostRead(t *testing.T) {
	host := &slowHost{entered: make(chan struct{}), ended: make(chan struct{})}
	i := &plugInstance{host: host, instance: "inst-1"}
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- i.serve(t.Context(), inR, outW) }()
	defer func() { inW.Close(); <-done }()
	send := func(v map[string]any) {
		t.Helper()
		raw, _ := json.Marshal(v)
		if err := listen.WriteFrameTo(inW, raw, instanceFrameLimit); err != nil {
			t.Fatal(err)
		}
	}
	answered := func() int {
		t.Helper()
		frame, err := listen.ReadFrameFrom(outR, instanceFrameLimit)
		if err != nil {
			t.Fatal(err)
		}
		var reply struct {
			ID int `json:"id"`
		}
		if err := json.Unmarshal(frame, &reply); err != nil {
			t.Fatalf("%s: %v", frame, err)
		}
		return reply.ID
	}
	read := appmodel.EncodeReadRequest(&appmodel.ReadRequest{Context: appmodel.ContextRef{Instance: "inst-1", Context: connectionContext, Epoch: instanceEpoch}, Entities: []string{hostEntity}, Limit: 1})
	call := func(id int, tool string, arguments any) {
		send(map[string]any{"jsonrpc": "2.0", "id": id, "method": "tools/call", "params": map[string]any{"name": tool, "arguments": arguments}})
	}
	call(1, "app_read", json.RawMessage(read))
	<-host.entered
	call(2, "app_read", json.RawMessage(read))
	call(3, "app_contexts", map[string]any{})
	if id := answered(); id != 3 {
		t.Fatalf("answer %d came first; app_contexts waited for the host read", id)
	}
	send(map[string]any{"jsonrpc": "2.0", "method": "notifications/cancelled", "params": map[string]any{"requestId": 1}})
	send(map[string]any{"jsonrpc": "2.0", "method": "notifications/cancelled", "params": map[string]any{"requestId": 2}})
	<-host.ended
	// Cancelled reads answer nothing: the next answer is the next call's.
	call(4, "app_contexts", map[string]any{})
	if id := answered(); id != 4 {
		t.Fatalf("a cancelled read answered (%d)", id)
	}
	if n := host.reads.Load(); n != 1 {
		t.Fatalf("two waiting reads ran %d host reads, want one shared", n)
	}
}

// connectHost's UpdateConnection waits for its release, then connects.
type connectHost struct {
	turnHost
	entered, release chan struct{}
	connected        atomic.Bool
}

func (h *connectHost) Connection(context.Context) (Connection, error) {
	return Connection{Connected: h.connected.Load()}, nil
}
func (h *connectHost) UpdateConnection(context.Context) error {
	close(h.entered)
	<-h.release
	h.connected.Store(true)
	return nil
}

// A connection command runs to its end although its caller cancelled it,
// and answers; a connection read after it reports the new state.
func TestConnectionCommandFinishesAfterItsCancel(t *testing.T) {
	host := &connectHost{entered: make(chan struct{}), release: make(chan struct{})}
	i := &plugInstance{host: host, instance: "inst-1"}
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- i.serve(t.Context(), inR, outW) }()
	defer func() { inW.Close(); <-done }()
	send := func(v map[string]any) {
		t.Helper()
		raw, _ := json.Marshal(v)
		if err := listen.WriteFrameTo(inW, raw, instanceFrameLimit); err != nil {
			t.Fatal(err)
		}
	}
	reply := func() string {
		t.Helper()
		frame, err := listen.ReadFrameFrom(outR, instanceFrameLimit)
		if err != nil {
			t.Fatal(err)
		}
		return string(frame)
	}
	send(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": connectionUpdate, "arguments": map[string]any{}}})
	<-host.entered
	send(map[string]any{"jsonrpc": "2.0", "method": "notifications/cancelled", "params": map[string]any{"requestId": 1}})
	close(host.release)
	if got := reply(); !strings.Contains(got, `"id":1`) || !strings.Contains(got, "applied") {
		t.Fatalf("the cancelled connect: %s", got)
	}
	read := appmodel.EncodeReadRequest(&appmodel.ReadRequest{Context: appmodel.ContextRef{Instance: "inst-1", Context: connectionContext, Epoch: instanceEpoch}, Entities: []string{hostEntity}, Limit: 1})
	send(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/call", "params": map[string]any{"name": "app_read", "arguments": json.RawMessage(read)}})
	if got := reply(); !strings.Contains(got, `\"connected\":true`) {
		t.Fatalf("the read after the connect: %s", got)
	}
}
