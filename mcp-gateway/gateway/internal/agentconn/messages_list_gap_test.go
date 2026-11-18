package agentconn

import (
	"context"
	"testing"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// listingGaps answers gap to its first gaps listings, as the runtime does
// while an app's instance registers between its two reads, then lists the
// caller's own chat.
type listingGaps struct {
	nativeMessages
	gaps, lists int
}

func (l *listingGaps) InboxesList(msg.InboxQuery) (msg.InboxPage, error) {
	l.lists++
	if l.lists <= l.gaps {
		return msg.InboxPage{Outcome: msg.OutcomeGap, Inboxes: []msg.Inbox{}}, nil
	}
	mine := true
	return msg.InboxPage{Outcome: msg.OutcomePage, Inboxes: []msg.Inbox{{Program: "app:example", Context: "chat-own", Mine: &mine}}}, nil
}

// A chat that lists its inboxes while the runtime's listing changes reads
// its own chat: the first page is read again from its start.
func TestInboxListReadsAFirstPageAgainAfterAGap(t *testing.T) {
	native := &listingGaps{gaps: 2}
	backend := &messagesBackend{native: func(context.Context) (nativeMessages, error) { return native, nil }}
	page, err := backend.MessagesInboxesList(t.Context(), gateway.MessagesListInput{})
	if err != nil || page.Outcome != msg.OutcomePage || len(page.Inboxes) != 1 || page.Inboxes[0].Mine == nil || !*page.Inboxes[0].Mine {
		t.Fatalf("the listing after a gap answered %+v %v", page, err)
	}
	// A continued page keeps its gap: its position no longer stands.
	native = &listingGaps{gaps: 1}
	backend.native = func(context.Context) (nativeMessages, error) { return native, nil }
	if page, err := backend.MessagesInboxesList(t.Context(), gateway.MessagesListInput{Cursor: "x.y.1"}); err != nil || page.Outcome != msg.OutcomeGap {
		t.Fatalf("a continued page answered %+v %v", page, err)
	}
}
