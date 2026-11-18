package agentconn

import (
	"context"
	"errors"
	"sort"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// chatTitleView answers the runtime's inbox list and Prepare from the chats
// bound so far, each under its title. Only native response data is inert.
type chatTitleView struct{ *chaosRuntime }

func (r chatTitleView) rows() []wire.Inbox {
	r.mu.Lock()
	defer r.mu.Unlock()
	rows := []wire.Inbox{}
	for route, claim := range r.chatBindings {
		rows = append(rows, wire.Inbox{Program: "app:example-integration", Context: route, Revision: "native", ChatTitle: claim.ChatTitle})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Context < rows[j].Context })
	return rows
}

func (r chatTitleView) InboxesList(wire.InboxQuery) (wire.InboxPage, error) {
	return wire.InboxPage{Outcome: wire.OutcomePage, Inboxes: r.rows()}, nil
}

func (r chatTitleView) Prepare(string, string, wire.PrepareRequest) (wire.PrepareResult, error) {
	return wire.PrepareResult{Outcome: wire.OutcomeConflict, Reason: "ambiguous_receiver", Choices: r.rows()}, nil
}

// startedChatHost is a Host started for one chat: it names the chat at
// start, and its calls name none.
type startedChatHost struct{ id string }

func (h startedChatHost) ChatOf(context.Context, []byte) (wire.ChatBinding, error) {
	return wire.ChatBinding{}, errors.New("the call names no chat")
}

func (h startedChatHost) ChatAtStart(context.Context) (wire.ChatBinding, error) {
	return wire.ChatBinding{ChatID: h.id}, nil
}

// The same title set twice signals the presence once.
func TestSameChatTitleSignalsOnce(t *testing.T) {
	status := &messagesInboxStatus{titleChanged: make(chan struct{}, 2)}
	status.setChatTitle("Release")
	status.setChatTitle("Release")
	if got := len(status.titleChanged); got != 1 {
		t.Fatalf("%d signals for one title", got)
	}
}

func (startedChatHost) ChatLifecycle() bool { return true }
