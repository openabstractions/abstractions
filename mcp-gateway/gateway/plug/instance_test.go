package plug

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"sync"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstraction-identity/listen"
)

// turnHost resumes a closed chat with its own command line and records
// connection changes.
type turnHost struct {
	mu      sync.Mutex
	updates int
}

func (*turnHost) Program(context.Context) (Program, error) {
	return Program{Path: "agent.exe", Install: "agent", Version: "1.2"}, nil
}
func (*turnHost) Running(context.Context) (bool, error) { return false, nil }
func (*turnHost) TurnCommand(_ context.Context, t Turn) (Command, error) {
	if t.Resume == nil {
		return Command{}, ErrUnsupported
	}
	return Command{Program: "agent.exe", Args: []string{"--resume", t.Resume.HostChat, t.Pointer}}, nil
}
func (*turnHost) ChatOf(context.Context, []byte) (messages.ChatBinding, error) {
	return messages.ChatBinding{}, ErrNotFound
}
func (*turnHost) Connection(context.Context) (Connection, error) {
	return Connection{Connected: true}, nil
}
func (h *turnHost) UpdateConnection(context.Context) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.updates++
	return nil
}
func (*turnHost) RemoveConnection(context.Context) error { return ErrUnavailable }

// TestInstanceWakesAClosedChat drives the instance over its framed channel:
// the runtime reads the host version, wakes a chat it keeps, and runs the
// connection commands through the Host.
func TestInstanceWakesAClosedChat(t *testing.T) {
	host := &turnHost{}
	var started []Command
	i := &plugInstance{host: host, instance: "inst-1", application: testApplication, state: t.TempDir(), start: func(_ context.Context, c Command) error { started = append(started, c); return nil }}
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- i.serve(t.Context(), inR, outW) }()
	defer func() { inW.Close(); <-done }()
	n := 0
	call := func(tool string, arguments any) string {
		t.Helper()
		n++
		raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": n, "method": "tools/call", "params": map[string]any{"name": tool, "arguments": arguments}})
		if err := listen.WriteFrameTo(inW, raw, instanceFrameLimit); err != nil {
			t.Fatal(err)
		}
		frame, err := listen.ReadFrameFrom(outR, instanceFrameLimit)
		if err != nil {
			t.Fatal(err)
		}
		var reply struct {
			Result struct {
				Content []struct{ Text string } `json:"content"`
			} `json:"result"`
		}
		if json.Unmarshal(frame, &reply) != nil || len(reply.Result.Content) != 1 {
			t.Fatalf("%s: %s", tool, frame)
		}
		return reply.Result.Content[0].Text
	}
	read := appmodel.EncodeReadRequest(&appmodel.ReadRequest{Context: appmodel.ContextRef{Instance: "inst-1", Context: connectionContext, Epoch: instanceEpoch}, Entities: []string{hostEntity}, Limit: 1})
	if got := call("app_read", json.RawMessage(read)); !strings.Contains(got, `"host_version":"1.2"`) {
		t.Fatalf("host entity: %s", got)
	}
	got, err := applications.DecodeHostActivationResult([]byte(call(wakeVerb, map[string]any{"context": "chat-ctx", "pointer": "ptr-1", "chat": map[string]string{"chat_id": "chat-1", "chat_title": "Plan"}, "limit_host_tools": false})))
	if err != nil || got.Outcome != applications.HostActivationOutcomeApplied {
		t.Fatalf("wake: %+v %v", got, err)
	}
	// The turn's pointer carries the ticket minted for the wake key ptr-1.
	if len(started) != 1 || len(started[0].Args) != 3 || strings.Join(started[0].Args[:2], " ") != "--resume chat-1" || !strings.Contains(started[0].Args[2], "oa_messages_read, ticket ") {
		t.Fatalf("started %+v", started)
	}
	got, _ = applications.DecodeHostActivationResult([]byte(call(wakeVerb, map[string]string{"context": "unknown", "pointer": "ptr-2"})))
	if got.Outcome != applications.HostActivationOutcomeRefused || len(started) != 1 {
		t.Fatalf("an unrecorded context woke: %+v", got)
	}
	if out := call(connectionUpdate, map[string]any{}); !strings.Contains(out, "applied") || host.updates != 1 {
		t.Fatalf("connection.update: %s", out)
	}
	if out := call(connectionRemove, map[string]any{}); !strings.Contains(out, "failed") {
		t.Fatalf("connection.remove: %s", out)
	}
}

// hungHost never finishes UpdateConnection until its context ends.
type hungHost struct {
	turnHost
	entered chan struct{}
}

func (h *hungHost) UpdateConnection(ctx context.Context) error {
	close(h.entered)
	<-ctx.Done()
	return ctx.Err()
}

// TestInstanceEndsWhenTheRuntimeLeavesAHungCall: a Host method that hangs
// holds the instance's call until the runtime closes the instance's input,
// and then the instance ends.
func TestInstanceEndsWhenTheRuntimeLeavesAHungCall(t *testing.T) {
	host := &hungHost{entered: make(chan struct{})}
	i := &plugInstance{host: host, instance: "inst-1"}
	inR, inW := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- i.serve(t.Context(), inR, io.Discard) }()
	raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": connectionUpdate, "arguments": map[string]any{}}})
	if err := listen.WriteFrameTo(inW, raw, instanceFrameLimit); err != nil {
		t.Fatal(err)
	}
	<-host.entered
	inW.Close()
	// A hang here is the defect; the test binary's own timeout reports it.
	<-done
}

// resumeHost records the turn it was asked to run.
type resumeHost struct {
	turnHost
	turns []Turn
}

func (h *resumeHost) TurnCommand(_ context.Context, t Turn) (Command, error) {
	h.turns = append(h.turns, t)
	return Command{Program: "agent.exe"}, nil
}

// TestWakeResumesWithTheRuntimesChat: the wake payload's chat reaches
// TurnCommand as Resume.Chat; a payload without chat is refused; a launch
// naming another chat reaches the Host without its launch.
func TestWakeResumesWithTheRuntimesChat(t *testing.T) {
	host := &resumeHost{}
	i := &plugInstance{host: host, instance: "inst-1", application: testApplication, state: t.TempDir(), start: func(context.Context, Command) error { return nil }}
	folder := t.TempDir()
	wake := func(payload any) applications.HostActivationResult {
		raw, _ := json.Marshal(payload)
		return i.wake(t.Context(), raw)
	}
	launch := map[string]string{"session": "chat-1", "cwd": folder, "origin": "cli", "mode": "default"}
	if got := wake(map[string]any{"context": "ctx", "pointer": "p", "chat": map[string]any{"chat_id": "chat-1", "chat_title": "Plan", "launch": launch}, "limit_host_tools": false}); got.Outcome != applications.HostActivationOutcomeApplied {
		t.Fatalf("wake: %+v", got)
	}
	if len(host.turns) != 1 || host.turns[0].Resume == nil || host.turns[0].Resume.HostChat != "chat-1" ||
		host.turns[0].Resume.Chat.ChatTitle != "Plan" || host.turns[0].Resume.Chat.Launch == nil || host.turns[0].Resume.Chat.Launch.Cwd != folder {
		t.Fatalf("turn %+v", host.turns)
	}
	if got := wake(map[string]any{"context": "ctx", "pointer": "p"}); got.Outcome != applications.HostActivationOutcomeRefused || got.Reason != "invalid" {
		t.Fatalf("wake without chat: %+v", got)
	}
	launch["session"] = "chat-2"
	if got := wake(map[string]any{"context": "ctx", "pointer": "p2", "chat": map[string]any{"chat_id": "chat-1", "launch": launch}, "limit_host_tools": false}); got.Outcome != applications.HostActivationOutcomeApplied {
		t.Fatalf("wake: %+v", got)
	}
	if len(host.turns) != 2 || host.turns[1].Resume.Chat.ChatID != "chat-1" || host.turns[1].Resume.Chat.Launch != nil {
		t.Fatalf("a launch of another chat reached the Host: %+v", host.turns[1].Resume)
	}
}
