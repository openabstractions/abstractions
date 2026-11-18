package plug

import (
	"context"
	"encoding/json"
	"io"
	"testing"

	"github.com/openabstractions/abstraction-identity/listen"
)

// watchHost is a chatsHost whose watch hands its changed function out.
type watchHost struct {
	chatsHost
	changed chan func()
}

func (h *watchHost) WatchChats(ctx context.Context, changed func()) error {
	h.changed <- changed
	<-ctx.Done()
	return nil
}

// TestChatsWatchSendsOneNoticeUntilTheNextChatsCall: after the runtime's
// subscription, a Host's chat changes reach it as one
// notifications/resources/list_changed without chat facts, and the next
// notice waits for the runtime's chats call.
func TestChatsWatchSendsOneNoticeUntilTheNextChatsCall(t *testing.T) {
	h := &watchHost{changed: make(chan func(), 1)}
	i := &plugInstance{host: h, instance: "inst-1", application: testApplication, state: t.TempDir()}
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- i.serve(t.Context(), inR, outW) }()
	defer func() { inW.Close(); <-done }()
	send := func(v any) {
		raw, _ := json.Marshal(v)
		if err := listen.WriteFrameTo(inW, raw, instanceFrameLimit); err != nil {
			t.Fatal(err)
		}
	}
	method := func() (string, string) {
		frame, err := listen.ReadFrameFrom(outR, instanceFrameLimit)
		if err != nil {
			t.Fatal(err)
		}
		var m struct {
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		_ = json.Unmarshal(frame, &m)
		return m.Method, string(m.Params)
	}
	send(map[string]any{"jsonrpc": "2.0", "id": "sub-1", "method": "subscriptions/listen", "params": map[string]any{}})
	if got, _ := method(); got != "notifications/subscriptions/acknowledged" {
		t.Fatalf("subscription answer %q", got)
	}
	hostChanged := <-h.changed
	// The Host calls changed from its own goroutine; a notice write waits
	// for the runtime's read.
	go hostChanged()
	if got, params := method(); got != "notifications/resources/list_changed" || params != "" {
		t.Fatalf("notice %q %s", got, params)
	}
	// A second change before the chats call sends nothing, so it returns
	// without a reader.
	hostChanged()
	send(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": chatsTool, "arguments": map[string]string{}}})
	if got, _ := method(); got != "" {
		t.Fatalf("a second notice %q came before the chats answer", got)
	}
	go hostChanged()
	if got, _ := method(); got != "notifications/resources/list_changed" {
		t.Fatalf("after the chats call the notice is %q", got)
	}
}
