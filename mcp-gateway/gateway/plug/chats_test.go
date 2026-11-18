package plug

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/openabstractions/abstraction-identity/listen"
	"io"
	"iter"
	"strconv"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

type chatsHost struct {
	turnHost
	chats []messages.ListedChat
}

func (h *chatsHost) Chats(context.Context) iter.Seq2[messages.ListedChat, error] {
	return func(yield func(messages.ListedChat, error) bool) {
		for _, c := range h.chats {
			if !yield(c, nil) {
				return
			}
		}
	}
}

type atStartHost struct{ turnHost }

func (*atStartHost) ChatAtStart(context.Context) (messages.ChatBinding, error) {
	return messages.ChatBinding{ChatID: "chat-1"}, nil
}

// TestInstanceListsChatsInPages: over the instance's framed channel, a Host
// yielding 3,000 chats gives every chat once, newest first, across more than
// one page; a Host without HostChats lists none.
func TestInstanceListsChatsInPages(t *testing.T) {
	h := &chatsHost{}
	folder := strings.Repeat("f", 1000)
	for i := range 3000 {
		// Pairs share an updated time, so the cursor also orders by ID.
		h.chats = append(h.chats, messages.ListedChat{Chat: messages.ChatBinding{ChatID: fmt.Sprintf("chat-%05d", i), ChatTitle: "Plan " + strconv.Itoa(i)},
			UpdatedUnixMs: int64(10_000 - i/2), Cwd: `C:\work\` + folder})
	}
	list := func(host Host) ([]messages.ListedChat, int) {
		i := &plugInstance{host: host, instance: "inst-1", application: testApplication, state: t.TempDir()}
		inR, inW := io.Pipe()
		outR, outW := io.Pipe()
		done := make(chan error, 1)
		go func() { done <- i.serve(t.Context(), inR, outW) }()
		defer func() { inW.Close(); <-done }()
		var all []messages.ListedChat
		cursor, pages := "", 0
		for {
			pages++
			raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": pages, "method": "tools/call", "params": map[string]any{"name": chatsTool, "arguments": map[string]string{"cursor": cursor}}})
			if err := listen.WriteFrameTo(inW, raw, instanceFrameLimit); err != nil {
				t.Fatal(err)
			}
			frame, err := listen.ReadFrameFrom(outR, instanceFrameLimit)
			if err != nil {
				t.Fatalf("page %d: %v", pages, err)
			}
			var reply struct {
				Result struct {
					Content []struct{ Text string } `json:"content"`
				} `json:"result"`
			}
			if json.Unmarshal(frame, &reply) != nil || len(reply.Result.Content) != 1 {
				t.Fatalf("page %d: %.300s", pages, frame)
			}
			page, err := messages.DecodeChatsResult([]byte(reply.Result.Content[0].Text))
			if err != nil {
				t.Fatalf("page %d: %v", pages, err)
			}
			all = append(all, page.Chats...)
			if cursor = page.Cursor; cursor == "" {
				return all, pages
			}
		}
	}
	got, pages := list(h)
	if pages < 2 || len(got) != len(h.chats) {
		t.Fatalf("%d chats in %d pages, want %d in more than one", len(got), pages, len(h.chats))
	}
	for i, c := range got {
		if c.Chat.ChatID != h.chats[i].Chat.ChatID {
			t.Fatalf("chat %d is %s, want %s", i, c.Chat.ChatID, h.chats[i].Chat.ChatID)
		}
	}
	if got, _ := list(&startTurnHost{}); len(got) != 0 {
		t.Fatalf("a Host without HostChats listed %d chats", len(got))
	}
}

// TestChatAtStartReachesTheConnection: the plug passes a Host's ChatAtStart
// on, and a Host without it names no chat.
func TestChatAtStartReachesTheConnection(t *testing.T) {
	if got, err := (hostChat{host: &atStartHost{}}).ChatAtStart(t.Context()); err != nil || got.ChatID != "chat-1" {
		t.Fatalf("ChatAtStart = %+v, %v", got, err)
	}
	if _, err := (hostChat{host: &startTurnHost{}}).ChatAtStart(t.Context()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a Host without ChatAtStart answered %v", err)
	}
}

// TestAChatOutsideTheWireBoundsIsLeftOut: a chat whose title is longer than
// the wire carries is listed without its title; a chat that does not encode
// without one is left out; the other chats stay.
func TestAChatOutsideTheWireBoundsIsLeftOut(t *testing.T) {
	h := &chatsHost{chats: []messages.ListedChat{
		{Chat: messages.ChatBinding{ChatID: "long", ChatTitle: strings.Repeat("é", 500)}, UpdatedUnixMs: 3},
		{Chat: messages.ChatBinding{ChatID: "far", ChatTitle: "Far"}, UpdatedUnixMs: 2, Cwd: strings.Repeat("a", 5000)},
		{Chat: messages.ChatBinding{ChatID: "kept", ChatTitle: "Kept"}, UpdatedUnixMs: 1},
	}}
	page, err := chatsPage(t.Context(), h, nil)
	if err != nil || len(page.Chats) != 2 || page.Chats[0].Chat.ChatID != "long" || page.Chats[0].Chat.ChatTitle != "" || page.Chats[1].Chat.ChatID != "kept" {
		t.Fatalf("page: %+v %v", page, err)
	}
}
