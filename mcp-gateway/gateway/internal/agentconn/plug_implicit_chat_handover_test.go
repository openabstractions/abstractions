package agentconn

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/handover"
)

// implicitChatHost binds every call to the chat its session variable names
// and serves no chat lifecycle tools, as the Codex plug's Host does.
type implicitChatHost struct{}

func (implicitChatHost) ChatOf(context.Context, []byte) (msg.ChatBinding, error) {
	chat := os.Getenv("OA_HANDOVER_FIXTURE_CHAT")
	if chat == "" {
		return msg.ChatBinding{}, errors.New("the fixture names no chat")
	}
	return msg.ChatBinding{ChatID: chat}, nil
}

// A chat whose host bound it through its first inbox call, with no
// oa_chat_start, has its receiver on the successor as soon as the hand-over
// commits, before the host calls again.
func TestHandOverKeepsAChatBoundWithoutAStart(t *testing.T) {
	shortenAgentTiming(t)
	t.Setenv("OA_HANDOVER_FIXTURE_CHAT", "local_implicit_chat")
	old, fresh := newChatSendRuntime(), newChatSendRuntime()
	h := startAgentHandoverHostOn(t, "oa-codex-integration", implicitChatHost{}, old, fresh, 1, "2025-06-18", true)
	h.adopt()
	if out, text := h.call(gateway.ToolMessagesInboxOpen, map[string]any{}); out.IsError {
		t.Fatal("opening the chat's inbox", text)
	}
	if a := allocationsOf(old); len(a) == 0 || a[0].binding.ChatID != "local_implicit_chat" {
		t.Fatal("the first helper did not bind the chat", a)
	}
	h.moveImage(old)
	if !h.stdio.Request(testCaller(t)) {
		t.Fatal("a moved helper could not hand over")
	}
	if err := h.stdio.AwaitSuccessor(testCaller(t)); err != nil {
		t.Fatal(err)
	}
	if a := allocationsOf(fresh); len(a) == 0 || a[0].binding.ChatID != "local_implicit_chat" {
		t.Fatal("the successor holds no receiver for the chat until the host calls again", a)
	}
}

// Closing a chat's receiver forgets the chat the relay remembered for a
// successor, and the next bind is remembered in its place.
func TestClosingAChatReceiverForgetsTheRememberedChat(t *testing.T) {
	relay := handover.New(strings.NewReader(""), io.Discard, handover.Options{})
	lifetime := withAgentStdio(context.Background(), &agentStdio{Relay: relay})
	relay.BindThread("local_first_chat")
	h := &hostChatBinding{lifetime: lifetime, stop: func() {}, boundChat: "local_first_chat"}
	h.release()
	if bound := relay.BoundThread(); bound != "" {
		t.Fatalf("the relay still remembers %q after the receiver closed", bound)
	}
	relay.BindThread("local_second_chat")
	if bound := relay.BoundThread(); bound != "local_second_chat" {
		t.Fatalf("the next bind is not remembered: %q", bound)
	}
	h = &hostChatBinding{lifetime: lifetime, stop: func() {}, boundChat: "local_other_chat"}
	h.retire()
	if bound := relay.BoundThread(); bound != "local_second_chat" {
		t.Fatalf("closing another chat's receiver cleared %q", bound)
	}
}
