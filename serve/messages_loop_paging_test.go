package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

func TestMessageLoopPagesListEveryStop(t *testing.T) {
	state := messageLoopSettingsPage{Revision: strings.Repeat("a", 64), Replies: 6}
	first, second := fmt.Sprintf("%064x", 1), fmt.Sprintf("%064x", 2)
	pair := messageLoopPairState{messageLoopPairIdentity: messageLoopPairIdentity{first, "claude", "codex"}, Replies: new(12)}
	for i := 1050; i >= 1; i-- {
		pair.Stops = append(pair.Stops, messageLoopStop{Conversation: fmt.Sprintf("%064x", i), StopID: fmt.Sprintf("%048x", i), StoppedAt: int64(i)})
	}
	state.Pairs = []messageLoopPairState{{messageLoopPairIdentity: messageLoopPairIdentity{second, "claude", "opencode"}}, pair}
	cursor := messageLoopCursor{key: "runtime-key", epoch: "runtime-epoch", operator: "panel-process"}

	var after string
	total, calls, emptyRows := 0, 0, 0
	for {
		calls++
		if calls > 5 {
			t.Fatal("pagination did not finish")
		}
		position, revision, valid := cursor.decode(after)
		if !valid || after != "" && revision != state.Revision || len(after) > 256 {
			t.Fatalf("bad continuation from page %d: %q, revision %q", calls-1, after, revision)
		}
		page := pageMessageLoopSettings(state, cursor, position)
		if page.Outcome != msg.OutcomePage || page.Revision != state.Revision || len(msg.EncodeLoopPage(&page)) > messageLoopPageBytes {
			t.Fatalf("invalid page %d: %s %q", calls, page.Outcome, page.Revision)
		}
		before := total
		for _, row := range page.Pairs {
			switch row.ID {
			case first:
				if row.FirstApplication != "claude" || row.SecondApplication != "codex" || row.Replies == nil || *row.Replies != 12 {
					t.Fatalf("page %d changed the repeated pair: %+v", calls, row)
				}
				for _, stop := range row.Stops {
					total++
					if stop.Conversation != fmt.Sprintf("%064x", total) || stop.ID != fmt.Sprintf("%048x", total) {
						t.Fatalf("stop %d was skipped, repeated or changed: %+v", total, stop)
					}
				}
			case second:
				if total != 1050 || len(row.Stops) != 0 {
					t.Fatalf("empty row was out of order or had stops: %+v", row)
				}
				emptyRows++
			default:
				t.Fatalf("unexpected row %q", row.ID)
			}
		}
		if total-before > messageLoopPageStops {
			t.Fatalf("page %d contained %d stops", calls, total-before)
		}
		if page.Cursor == "" {
			break
		}
		after = page.Cursor
	}
	if total != 1050 || calls != 5 || emptyRows != 1 {
		t.Fatalf("got %d stops, %d pages and %d empty pairs", total, calls, emptyRows)
	}
	for name, changed := range map[string]messageLoopCursor{
		"operator": {cursor.key, cursor.epoch, "another-process"},
		"epoch":    {cursor.key, "new-runtime", cursor.operator},
		"secret":   {"different-key", cursor.epoch, cursor.operator},
	} {
		t.Run(name, func(t *testing.T) {
			if _, _, valid := changed.decode(after); valid {
				t.Fatal("foreign cursor authenticated")
			}
		})
	}
	for _, tampered := range []string{after + "0", strings.Repeat("b", 64) + after[64:]} {
		if _, _, valid := cursor.decode(tampered); valid {
			t.Fatal("tampered cursor authenticated")
		}
	}
}

func TestMessageLoopPageStopsAtEncodedBound(t *testing.T) {
	page := msg.LoopPage{Outcome: msg.OutcomePage, Revision: strings.Repeat("a", 64), Replies: 6, Pairs: []msg.LoopPair{{
		ID: strings.Repeat("1", 64), FirstApplication: "claude", SecondApplication: "codex",
	}}}
	for i := range 3 {
		page.Pairs[0].Stops = append(page.Pairs[0].Stops, msg.LoopStop{
			Conversation: fmt.Sprintf("%064x", i+1), ID: fmt.Sprintf("%048x", i+1), StoppedAtUnixMs: int64(i),
		})
	}
	cursor := messageLoopCursor{key: "key", epoch: "epoch", operator: "panel"}
	one := page
	one.Pairs = slices.Clone(page.Pairs)
	one.Pairs[0].Stops = one.Pairs[0].Stops[:1]
	one.Cursor = cursor.encode(messageLoopPosition{one.Pairs[0].ID, one.Pairs[0].Stops[0].Conversation}, page.Revision)
	limit := len(msg.EncodeLoopPage(&one))
	cut := boundMessageLoopPage(page, cursor, false, limit)
	if cut.Outcome != msg.OutcomePage || len(cut.Pairs) != 1 || len(cut.Pairs[0].Stops) != 1 || cut.Cursor != one.Cursor || len(msg.EncodeLoopPage(&cut)) != limit {
		t.Fatalf("expected the first stop at the byte limit: %+v", cut)
	}
}
