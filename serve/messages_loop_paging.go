package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"slices"
	"sort"
	"strings"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

const messageLoopPageStops = 256
const messageLoopPagePairs = 2080
const messageLoopPageBytes = 960 << 10
const messageLoopCursorBytes = 3*sha256.Size*2 + 3 + (sha256.Size*8+5)/6

type messageLoopPosition struct {
	pair, conversation string
}

type messageLoopCursor struct {
	key, epoch, operator string
}

func (c messageLoopCursor) encode(position messageLoopPosition, revision string) string {
	mac := hmac.New(sha256.New, []byte(c.key))
	fmt.Fprintf(mac, "%s\x00%s\x00%s\x00%s\x00%s", c.epoch, c.operator, revision, position.pair, position.conversation)
	return revision + "." + position.pair + "." + position.conversation + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (c messageLoopCursor) decode(token string) (messageLoopPosition, string, bool) {
	if token == "" {
		return messageLoopPosition{}, "", true
	}
	revision, rest, ok := strings.Cut(token, ".")
	pair, rest, paired := strings.Cut(rest, ".")
	conversation, _, tagged := strings.Cut(rest, ".")
	if !ok || !paired || !tagged || !oasetup.AgentHex(revision, 32) || !oasetup.AgentHex(pair, 32) || (conversation != "" && !oasetup.AgentHex(conversation, 32)) {
		return messageLoopPosition{}, "", false
	}
	position := messageLoopPosition{pair, conversation}
	return position, revision, hmac.Equal([]byte(token), []byte(c.encode(position, revision)))
}

func emptyMessageLoopPage(outcome msg.Outcome) msg.LoopPage {
	return msg.LoopPage{Outcome: outcome, Pairs: []msg.LoopPair{}}
}

func pageMessageLoopSettings(state messageLoopSettingsPage, cursor messageLoopCursor, position messageLoopPosition) msg.LoopPage {
	slices.SortFunc(state.Pairs, func(a, b messageLoopPairState) int { return strings.Compare(a.ID, b.ID) })
	page := emptyMessageLoopPage(msg.OutcomePage)
	page.Revision, page.Replies = state.Revision, int32(state.Replies)
	stops, more := 0, false
	for _, pair := range state.Pairs {
		if pair.ID < position.pair || (pair.ID == position.pair && position.conversation == "") {
			continue
		}
		slices.SortFunc(pair.Stops, func(a, b messageLoopStop) int { return strings.Compare(a.Conversation, b.Conversation) })
		rows := pair.Stops
		if pair.ID == position.pair {
			index := sort.Search(len(rows), func(i int) bool { return rows[i].Conversation > position.conversation })
			rows = rows[index:]
			if len(rows) == 0 {
				continue
			}
		}
		if len(page.Pairs) == messageLoopPagePairs || (len(rows) > 0 && stops == messageLoopPageStops) {
			more = true
			break
		}
		count := min(len(rows), messageLoopPageStops-stops)
		row := msg.LoopPair{ID: pair.ID, FirstApplication: pair.FirstApplication, SecondApplication: pair.SecondApplication, Stops: make([]msg.LoopStop, 0, count)}
		if pair.Replies != nil {
			row.Replies = new(int32(*pair.Replies))
		}
		for _, stop := range rows[:count] {
			row.Stops = append(row.Stops, msg.LoopStop{Conversation: stop.Conversation, ID: stop.StopID, StoppedAtUnixMs: stop.StoppedAt})
		}
		page.Pairs = append(page.Pairs, row)
		stops += count
		if count < len(rows) {
			more = true
			break
		}
	}
	return boundMessageLoopPage(page, cursor, more, messageLoopPageBytes)
}

func boundMessageLoopPage(page msg.LoopPage, cursor messageLoopCursor, more bool, byteLimit int) msg.LoopPage {
	if !more && len(msg.EncodeLoopPage(&page)) <= byteLimit {
		return page
	}
	// Reserve room for the longest cursor while measuring the generated wire
	// form. A cursor following a pair with no stops can be shorter.
	page.Cursor = strings.Repeat("0", messageLoopCursorBytes)
	if len(msg.EncodeLoopPage(&page)) > byteLimit {
		rows := page.Pairs
		count := sort.Search(len(rows), func(i int) bool {
			page.Pairs = rows[:i+1]
			return len(msg.EncodeLoopPage(&page)) > byteLimit
		})
		page.Pairs = rows[:count]
		next := rows[count]
		stops := next.Stops
		if len(stops) > 1 {
			firstOversize := sort.Search(len(stops), func(i int) bool {
				next.Stops = stops[:i+1]
				page.Pairs = rows[:count+1]
				page.Pairs[count] = next
				return len(msg.EncodeLoopPage(&page)) > byteLimit
			})
			if firstOversize > 0 {
				page.Pairs[count].Stops = stops[:firstOversize]
				page.Pairs = rows[:count+1]
			} else {
				page.Pairs = rows[:count]
			}
		}
	}
	if len(page.Pairs) == 0 {
		return emptyMessageLoopPage(msg.OutcomeUnavailable)
	}
	last := page.Pairs[len(page.Pairs)-1]
	position := messageLoopPosition{pair: last.ID}
	if len(last.Stops) > 0 {
		position.conversation = last.Stops[len(last.Stops)-1].Conversation
	}
	page.Cursor = cursor.encode(position, page.Revision)
	return page
}
