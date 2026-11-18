package main

import (
	"context"
	"testing"
	"time"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	identity "github.com/openabstractions/abstraction-identity"
)

// A page the runtime answered to a helper that ended before it waited again
// has no proof that the host received it. The next helper of the chat is
// offered it again. The host's own cursor is that proof: a host that read
// the page passes its cursor as after through the next helper, and that
// read acknowledges the page and offers it no more.
func TestPageOfAnEndedHelperIsOfferedAgainUntilTheHostNamesItsCursor(t *testing.T) {
	for _, hostCursor := range []bool{false, true} {
		name := "no cursor from the host"
		if hostCursor {
			name = "host passes its cursor"
		}
		t.Run(name, func(t *testing.T) {
			s, now, sender, request := messagesStoreFixture(t)
			ctx := context.Background()
			if out := s.accept(ctx, sender, "receiver", request, false, ""); out.Outcome != msg.OutcomeSent {
				t.Fatal(out)
			}
			old := identity.Process{PID: 61, StartTime: now.Add(-time.Minute), Generation: 1}
			next := identity.Process{PID: 62, StartTime: *now, Generation: 1}
			wait := func(owner, after string) msg.Page {
				t.Helper()
				allowed := messagesPermitted(t, s, sender, "receiver", request.Context)
				page, _ := s.deliveryPage(ctx, sender.Account, "receiver", request.Context, owner, after, true, allowed, nil)
				if page.Outcome != msg.OutcomePage {
					t.Fatal(page)
				}
				s.markAnswered(ctx, sender.Account, "receiver", request.Context, page.Cursor, owner)
				return page
			}
			first := wait(messageDeliveryOwner("s", "i", old), "")
			if len(first.Messages) != 1 {
				t.Fatal("the old helper's Wait returns the message", first)
			}
			// The old helper ends without a hand-over and never waits again.
			after := ""
			if hostCursor {
				after = first.Cursor
			}
			page := wait(messageDeliveryOwner("s", "j", next), after)
			if !hostCursor && len(page.Messages) != 1 {
				t.Fatal("the next helper is not offered a page nobody proved read", page)
			}
			if hostCursor && len(page.Messages) != 0 {
				t.Fatal("the host named the page's cursor and the next helper is offered it again", page)
			}
			key := s.key(sender, request.IdempotencyKey)
			if record, err := s.readRecord(ctx, key); err != nil || record == nil || record.Acked != hostCursor {
				t.Fatal("the message is acknowledged exactly when the host named its cursor", record, err)
			}
		})
	}
}
