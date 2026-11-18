package main

import (
	"context"
	"path/filepath"
	"slices"
	"testing"
	"time"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	identity "github.com/openabstractions/abstraction-identity"
)

// deliveryRunFixture accepts A1 full, B1 reply-only, C1 reply-only and A2
// full for one receiving chat and returns the store, the bodies by message
// ID, and each message's level by record key.
func deliveryRunFixture(t *testing.T) (*messageStore, *time.Time, messageActor, msg.SendRequest, map[string]bool) {
	t.Helper()
	s, now, sender, request := messagesStoreFixture(t)
	levels := map[string]bool{}
	for i, id := range []string{"a1", "b1", "c1", "a2"} {
		r := request
		r.IdempotencyKey = "run-" + id
		r.Body = id
		if out := s.accept(context.Background(), sender, "receiver", r, false, ""); out.Outcome != msg.OutcomeSent {
			t.Fatal(out)
		}
		levels[s.key(sender, r.IdempotencyKey)] = i == 0 || i == 3
		*now = now.Add(time.Millisecond)
	}
	return s, now, sender, request, levels
}

func runPageBodies(page msg.Page) []string {
	bodies := []string{}
	for _, m := range page.Messages {
		bodies = append(bodies, m.Body)
	}
	return bodies
}

// A woken turn's read returns the waiting messages of the turn's level in
// arrival order and goes on past the others; they stay unread at their
// place, and a later read of their level returns each of them once. A read
// in a turn OA did not start returns every level.
func TestEachWokenReadReadsItsOwnLevel(t *testing.T) {
	ctx := context.Background()
	full, replyOnly := true, false
	s, now, sender, request, levels := deliveryRunFixture(t)
	owner := messageDeliveryOwner("s", "i", identity.Process{PID: 61, StartTime: now.Add(-time.Minute), Generation: 1})
	read := func(only *bool) []string {
		t.Helper()
		page, _ := s.deliveryRun(ctx, sender.Account, "receiver", request.Context, owner, "", true, messagesPermitted(t, s, sender, "receiver", request.Context), nil, levels, only)
		if page.Outcome != msg.OutcomePage {
			t.Fatal(page)
		}
		s.markAnswered(ctx, sender.Account, "receiver", request.Context, page.Cursor, owner)
		return runPageBodies(page)
	}
	var got []string
	for _, step := range []struct {
		only *bool
		want []string
	}{
		{&full, []string{"a1", "a2"}},
		{&full, []string{}},
		{&replyOnly, []string{"b1", "c1"}},
		{&replyOnly, []string{}},
		{nil, []string{}},
	} {
		bodies := read(step.only)
		if !slices.Equal(bodies, step.want) {
			t.Fatalf("read at %v: %v, want %v", step.only, bodies, step.want)
		}
		got = append(got, bodies...)
	}
	if !slices.Equal(got, []string{"a1", "a2", "b1", "c1"}) {
		t.Fatal("read", got)
	}

	// The person's own turn reads every level in arrival order.
	s2, now2, sender2, request2, levels2 := deliveryRunFixture(t)
	owner2 := messageDeliveryOwner("s", "i", identity.Process{PID: 62, StartTime: now2.Add(-time.Minute), Generation: 1})
	page, _ := s2.deliveryRun(ctx, sender2.Account, "receiver", request2.Context, owner2, "", true, messagesPermitted(t, s2, sender2, "receiver", request2.Context), nil, levels2, nil)
	if bodies := runPageBodies(page); !slices.Equal(bodies, []string{"a1", "b1", "c1", "a2"}) {
		t.Fatal("person's read", bodies)
	}
}

// A page answered to one process and replayed to another with fewer
// messages, after a runtime restart, a changed level or a changed permission,
// keeps acknowledging exactly what it showed: its process's next Wait commits
// every message it was shown, a helper that still holds the page commits it
// by its cursor, and no message is shown again.
func TestAReplayedPageAcknowledgesWhatItShowed(t *testing.T) {
	ctx := context.Background()
	full := true
	for _, commitBy := range []string{"next-wait", "held-cursor", "woken-turn-end"} {
		t.Run(commitBy, func(t *testing.T) {
			s, now, sender, request, levels := deliveryRunFixture(t)
			person := messageDeliveryOwner("s", "i", identity.Process{PID: 71, StartTime: now.Add(-time.Minute), Generation: 1})
			woken := messageDeliveryOwner("s", "j", identity.Process{PID: 72, StartTime: now.Add(-time.Minute), Generation: 1})
			// The person's turn is answered A1, B1, C1 and A2.
			first, _ := s.deliveryRun(ctx, sender.Account, "receiver", request.Context, person, "", true, messagesPermitted(t, s, sender, "receiver", request.Context), nil, levels, nil)
			if bodies := runPageBodies(first); len(bodies) != 4 {
				t.Fatal("first page", bodies)
			}
			s.markAnswered(ctx, sender.Account, "receiver", request.Context, first.Cursor, person)
			// The runtime restarts from the stored inbox.
			restarted, err := openMessageStore(filepath.Dir(s.dir), s.now)
			if err != nil {
				t.Fatal(err)
			}
			s = restarted
			// A woken full turn of another process reads before the person's
			// process waits again, and B's permission has ended meanwhile.
			permitted := messagesPermitted(t, s, sender, "receiver", request.Context)
			delete(permitted, s.key(sender, "run-b1"))
			replay, _ := s.deliveryRun(ctx, sender.Account, "receiver", request.Context, woken, "", true, permitted, nil, levels, &full)
			if bodies := runPageBodies(replay); !slices.Equal(bodies, []string{"a1", "a2"}) || replay.Cursor == first.Cursor {
				t.Fatal("replayed page", bodies, replay.Cursor == first.Cursor)
			}
			s.markAnswered(ctx, sender.Account, "receiver", request.Context, replay.Cursor, woken)
			switch commitBy {
			case "next-wait":
				s.deliveryRun(ctx, sender.Account, "receiver", request.Context, person, "", true, messagesPermitted(t, s, sender, "receiver", request.Context), nil, levels, nil)
			case "held-cursor":
				// A helper hands the page it held and acknowledges it by its
				// cursor from another receiving process.
				helper := messageDeliveryOwner("s", "k", identity.Process{PID: 73, StartTime: now.Add(-time.Minute), Generation: 1})
				s.deliveryRun(ctx, sender.Account, "receiver", request.Context, helper, first.Cursor, true, messagesPermitted(t, s, sender, "receiver", request.Context), nil, levels, &full)
			case "woken-turn-end":
				if cursor := s.answeredCursor(ctx, sender.Account, "receiver", request.Context, messageOwnerProcessOf(person)); cursor != first.Cursor {
					t.Fatal("answered cursor", cursor)
				}
				committed, err := s.commitTurnPage(ctx, sender.Account, "receiver", request.Context, messageOwnerProcessOf(person), first.Cursor)
				if err != nil || !committed {
					t.Fatal(committed, err)
				}
			}
			for _, key := range []string{"run-a1", "run-b1", "run-c1", "run-a2"} {
				r, err := s.readRecord(ctx, s.key(sender, key))
				if err != nil || r == nil || !r.Acked {
					t.Fatalf("%s acknowledged: %+v %v", key, r, err)
				}
			}
			// Nobody is shown any of them again.
			for _, owner := range []string{woken, person} {
				page, _ := s.deliveryRun(ctx, sender.Account, "receiver", request.Context, owner, "", true, messagesPermitted(t, s, sender, "receiver", request.Context), nil, levels, nil)
				if bodies := runPageBodies(page); len(bodies) != 0 {
					t.Fatal("shown again", bodies)
				}
			}
		})
	}
}
