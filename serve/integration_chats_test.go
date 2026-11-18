package main

import (
	"context"
	"errors"
	"fmt"
	"testing"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// integrationChatsStandIn answers an instance's chats pages from chats,
// two at a time, or err.
func integrationChatsStandIn(chats []msg.ListedChat, err error, calls *int) func(context.Context, string, string, string, string) (*msg.ChatsResult, error) {
	return func(_ context.Context, _, _, _, cursor string) (*msg.ChatsResult, error) {
		*calls++
		if err != nil {
			return nil, err
		}
		start := 0
		if cursor != "" {
			fmt.Sscanf(cursor, "%d", &start)
		}
		end := min(start+2, len(chats))
		page := &msg.ChatsResult{Chats: chats[start:end]}
		if end < len(chats) {
			page.Cursor = fmt.Sprint(end)
		}
		return page, nil
	}
}

func chatsFixtureTarget() applicationMessageStartRequest {
	return applicationMessageStartRequest{Application: "fixture-agent", Program: "fixture-program", Account: "owner", Session: "desktop", Integration: &integrationWakeDeclaration{}}
}

func chatsFixtureName(program, chat string) string { return "chat-" + program + "-" + chat }

// TestDiscoveryAsksIntegrationInstance: an integration's chats come from its
// instance's pages until the cursor is empty, each named by its chat-*
// context and carrying its folder and launch facts.
func TestDiscoveryAsksIntegrationInstance(t *testing.T) {
	folder := t.TempDir()
	var chats []msg.ListedChat
	for i := range 5 {
		chats = append(chats, msg.ListedChat{Chat: msg.ChatBinding{ChatID: fmt.Sprintf("c%d", i), ChatTitle: fmt.Sprintf("Plan %d", i),
			Launch: &msg.ChatLaunch{Session: fmt.Sprintf("c%d", i), Origin: msg.ChatOriginCli, Cwd: folder}}, UpdatedUnixMs: int64(100 - i), Cwd: folder})
	}
	calls := 0
	d := &applicationDirectory{integrationChats: integrationChatsStandIn(chats, nil, &calls)}
	got, err := d.listAgentChats(t.Context(), chatsFixtureTarget(), chatsFixtureName)
	if err != nil || len(got) != 5 || calls != 3 {
		t.Fatalf("%d chats in %d pages: %v", len(got), calls, err)
	}
	if got[0].Context != "chat-fixture-program-c0" || got[0].Title != "Plan 0" || got[0].Cwd == "" || got[0].Origin != string(msg.ChatOriginCli) || got[0].Updated != 100 {
		t.Fatalf("first chat: %+v", got[0])
	}
	if row := discoveredChatRecord(got[0]); row.Launch == nil || row.Launch.Session != "c0" {
		t.Fatalf("the listed launch did not reach the chat's record: %+v", row)
	}
}

// TestUnknownChatsToolListsNone: an instance that answers that it has no
// chats tool lists none. An instance that cannot answer now keeps the error,
// so the earlier snapshot stays.
func TestUnknownChatsToolListsNone(t *testing.T) {
	calls := 0
	d := &applicationDirectory{integrationChats: integrationChatsStandIn(nil, errIntegrationChatsUnknown, &calls)}
	got, err := d.listAgentChats(t.Context(), chatsFixtureTarget(), chatsFixtureName)
	if err != nil || len(got) != 0 {
		t.Fatalf("an instance without the chats tool: %+v %v", got, err)
	}
	busy := errors.New("instance did not answer")
	d.integrationChats = integrationChatsStandIn(nil, busy, &calls)
	if _, err := d.listAgentChats(t.Context(), chatsFixtureTarget(), chatsFixtureName); !errors.Is(err, busy) {
		t.Fatalf("an unanswered listing: %v", err)
	}
}

// TestChatPagesStopOnARepeatedCursor: an instance whose cursors come round
// again, or whose pages bring no new chat, ends the listing with the chats
// read so far.
func TestChatPagesStopOnARepeatedCursor(t *testing.T) {
	chat := func(id string) msg.ListedChat {
		return msg.ListedChat{Chat: msg.ChatBinding{ChatID: id, ChatTitle: id}}
	}
	for name, pages := range map[string]func(cursor string, call int) *msg.ChatsResult{
		"cursor comes round": func(cursor string, call int) *msg.ChatsResult {
			next := map[string]string{"": "a", "a": "b", "b": "a"}[cursor]
			return &msg.ChatsResult{Chats: []msg.ListedChat{chat(fmt.Sprintf("c%d", call))}, Cursor: next}
		},
		"no new chat": func(cursor string, call int) *msg.ChatsResult {
			return &msg.ChatsResult{Chats: []msg.ListedChat{chat("c0")}, Cursor: fmt.Sprint(call)}
		},
	} {
		t.Run(name, func(t *testing.T) {
			calls := 0
			d := &applicationDirectory{integrationChats: func(_ context.Context, _, _, _, cursor string) (*msg.ChatsResult, error) {
				calls++
				if calls > 20 {
					return nil, errors.New("the listing did not stop")
				}
				return pages(cursor, calls), nil
			}}
			got, err := d.integrationChatSessions(t.Context(), chatsFixtureTarget(), chatsFixtureName)
			if err != nil || len(got) == 0 {
				t.Fatalf("%d chats after %d pages: %v", len(got), calls, err)
			}
		})
	}
}
