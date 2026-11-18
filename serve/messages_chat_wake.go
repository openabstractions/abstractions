package main

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	cas "github.com/openabstractions/abstraction-cas/go"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// The runtime decides each wake. A chat's record holds, per tool level, the
// newest wake key a wake at that level covered. Its headers offer a wake only
// for an unread message newer than the key of the message's own level, so an
// idle chat gets one wake per new message, a message a turn of the other
// level left unread still gets its own, and no integration keeps a
// high-water mark, ledger or held pointer of its own.
type messageChatWake struct {
	Profile string
	// Woken covers full level. WokenReply covers reply-only level; a record
	// an earlier version wrote has none, and its Woken covered both.
	Woken      string
	WokenReply *string `json:",omitempty"`
	// Blocked names why the chat cannot be woken now: wake_unsupported
	// while its program has no way to start a turn. A successful wake
	// clears it.
	Blocked msg.WakeBlocked `json:",omitempty"`
	// Turn is the chat's started woken turn, kept for a runtime that
	// restarts during it. A record an earlier version wrote has none.
	Turn *messageChatTurn `json:",omitempty"`
}

// messageChatTurn is a started woken turn's tool level, the end of its lease
// in Unix milliseconds, and the wake key whose start began it. A record an
// earlier version wrote names no wake.
type messageChatTurn struct {
	Full  bool
	Until int64
	Wake  string `json:",omitempty"`
}

const messageChatWakeProfile = "messages-chat-wake@1"

func (s *messageStore) chatWakePath(account, receiver, contextName string) string {
	return filepath.Join(s.dir, "cursors", messageDigest(account+"\x00"+receiver+"\x00"+contextName)+"-wake.json")
}

// chatWoken is the newest wake key a wake covered for this chat at full and
// at reply-only level. A missing or unreadable record covers nothing: the
// chat may get one more wake.
func (s *messageStore) chatWoken(ctx context.Context, account, receiver, contextName string) (full, replyOnly string) {
	raw, err := cas.ReadLimitContext(ctx, s.chatWakePath(account, receiver, contextName), 1024)
	if err != nil || raw == nil {
		return "", ""
	}
	var w messageChatWake
	if messageStoredJSON(raw, &w) != nil || w.Profile != messageChatWakeProfile {
		return "", ""
	}
	return w.wokenAt(true), w.wokenAt(false)
}

func (w messageChatWake) wokenAt(full bool) string {
	if full || w.WokenReply == nil {
		return w.Woken
	}
	return *w.WokenReply
}

// changeChatWake edits this chat's wake record; an unreadable one is replaced.
func (s *messageStore) changeChatWake(ctx context.Context, account, receiver, contextName string, edit func(w *messageChatWake) bool) error {
	err := cas.ChangeLimitContext(ctx, s.chatWakePath(account, receiver, contextName), 1024, func(raw []byte) ([]byte, error) {
		w := messageChatWake{Profile: messageChatWakeProfile}
		if raw != nil {
			var current messageChatWake
			if messageStoredJSON(raw, &current) == nil && current.Profile == messageChatWakeProfile {
				w = current
			}
		}
		if w.WokenReply == nil {
			reply := w.Woken
			w.WokenReply = &reply
		}
		if !edit(&w) && raw != nil {
			return raw, nil
		}
		return json.Marshal(w)
	})
	if errors.Is(err, cas.ErrNoValue) {
		return nil
	}
	return err
}

// recordChatWake records that a wake at level full covering this key reached
// the chat. Each level's key only moves forward.
func (s *messageStore) recordChatWake(ctx context.Context, account, receiver, contextName, wake string, full bool) error {
	if wake == "" {
		return nil
	}
	return s.changeChatWake(ctx, account, receiver, contextName, func(w *messageChatWake) bool {
		if w.wokenAt(full) >= wake {
			return false
		}
		if full {
			w.Woken = wake
		} else {
			*w.WokenReply = wake
		}
		return true
	})
}

// recordWokenTurn records in one edit that a woken turn at level full, begun
// by the wake owner, runs in this chat until until, and covers the wake key
// cover at that level when it is set.
func (s *messageStore) recordWokenTurn(ctx context.Context, account, receiver, contextName, owner, cover string, full bool, until time.Time) error {
	return s.changeChatWake(ctx, account, receiver, contextName, func(w *messageChatWake) bool {
		if cover != "" && w.wokenAt(full) < cover {
			if full {
				w.Woken = cover
			} else {
				*w.WokenReply = cover
			}
		}
		w.Turn = &messageChatTurn{Full: full, Until: until.UnixMilli(), Wake: owner}
		return true
	})
}

// clearWokenTurn ends the chat's started woken turn in its record: any turn
// when owner is empty, else only the turn the wake owner began.
func (s *messageStore) clearWokenTurn(ctx context.Context, account, receiver, contextName, owner string) error {
	if raw, err := cas.ReadLimitContext(ctx, s.chatWakePath(account, receiver, contextName), 1024); err == nil && raw == nil {
		return nil
	}
	return s.changeChatWake(ctx, account, receiver, contextName, func(w *messageChatWake) bool {
		if w.Turn == nil || owner != "" && w.Turn.Wake != owner {
			return false
		}
		w.Turn = nil
		return true
	})
}

// chatWokenTurn is the level of the started woken turn this chat's record
// keeps, or nil when it keeps none, its lease has ended or the record is
// unreadable.
func (s *messageStore) chatWokenTurn(ctx context.Context, account, receiver, contextName string, now time.Time) *bool {
	turn := s.chatStartedTurn(ctx, account, receiver, contextName, now)
	if turn == nil {
		return nil
	}
	full := turn.Full
	return &full
}

// chatStartedTurn is the started woken turn this chat's record keeps, or nil
// when it keeps none, its lease has ended or the record is unreadable.
func (s *messageStore) chatStartedTurn(ctx context.Context, account, receiver, contextName string, now time.Time) *messageChatTurn {
	raw, err := cas.ReadLimitContext(ctx, s.chatWakePath(account, receiver, contextName), 1024)
	if err != nil || raw == nil {
		return nil
	}
	var w messageChatWake
	if messageStoredJSON(raw, &w) != nil || w.Profile != messageChatWakeProfile || w.Turn == nil || now.UnixMilli() >= w.Turn.Until {
		return nil
	}
	return w.Turn
}

// uncoverChatWake lets every unread message of level full wake the chat once
// more: the person allowed a sender, whose messages now read at full level.
func (s *messageStore) uncoverChatWake(ctx context.Context, account, receiver, contextName string, full bool) error {
	return s.changeChatWake(ctx, account, receiver, contextName, func(w *messageChatWake) bool {
		if w.wokenAt(full) == "" {
			return false
		}
		if full {
			w.Woken = ""
		} else {
			*w.WokenReply = ""
		}
		return true
	})
}

// helperBlockedError is an error that says why OA cannot wake a chat
// through its helper. Its text is the wrapped error's.
type helperBlockedError struct {
	reason msg.WakeBlocked
	err    error
}

func (e *helperBlockedError) Error() string { return e.err.Error() }
func (e *helperBlockedError) Unwrap() error { return e.err }

func helperBlocked(reason msg.WakeBlocked, err error) error {
	return &helperBlockedError{reason: reason, err: err}
}

// wakeBlockedBy is the wake_blocked reason err carries, or wake_failed.
func wakeBlockedBy(err error) msg.WakeBlocked {
	var blocked *helperBlockedError
	if errors.As(err, &blocked) {
		return blocked.reason
	}
	return msg.WakeBlockedWakeFailed
}

// recordChatWakeBlocked marks a chat whose program cannot start a turn, or
// clears the mark after a wake that started one. A person's turn leaves it.
func (s *messageStore) recordChatWakeBlocked(ctx context.Context, account, receiver, contextName string, unsupported bool) error {
	reason := msg.WakeBlocked("")
	if unsupported {
		reason = msg.WakeBlockedWakeUnsupported
	}
	return s.recordChatWakeBlockedReason(ctx, account, receiver, contextName, reason)
}

// recordChatWakeBlockedReason marks a chat with reason, or clears the mark
// when reason is empty.
func (s *messageStore) recordChatWakeBlockedReason(ctx context.Context, account, receiver, contextName string, reason msg.WakeBlocked) error {
	err := cas.ChangeLimitContext(ctx, s.chatWakePath(account, receiver, contextName), 1024, func(raw []byte) ([]byte, error) {
		w := messageChatWake{Profile: messageChatWakeProfile}
		if raw != nil {
			var current messageChatWake
			if messageStoredJSON(raw, &current) == nil && current.Profile == messageChatWakeProfile {
				w = current
			}
		}
		next := reason
		if w.Blocked == next {
			return raw, nil
		}
		w.Blocked = next
		return json.Marshal(w)
	})
	if errors.Is(err, cas.ErrNoValue) {
		return nil
	}
	return err
}

// chatWakeBlocked is why a chat cannot be woken now, or nil when it can or
// its record is unreadable.
func (s *messageStore) chatWakeBlocked(ctx context.Context, account, receiver, contextName string) *msg.WakeBlocked {
	raw, err := cas.ReadLimitContext(ctx, s.chatWakePath(account, receiver, contextName), 1024)
	if err != nil || raw == nil {
		return nil
	}
	var w messageChatWake
	if messageStoredJSON(raw, &w) != nil || w.Profile != messageChatWakeProfile || w.Blocked == "" {
		return nil
	}
	blocked := w.Blocked
	return &blocked
}

// messageWakeOffers holds, per chat binding and observing process, the
// wake offered to that process since it last read: the newest key, when,
// the highest key ever offered, how many new keys went out and how many
// pauses passed. A headers read offers its chat's waiting keys together:
//   - The first messageWakeNewOffers new keys go out at once.
//   - Within one wake lease the same newest key stays offered, and the
//     helper issues one ticket for it. A key lower than the one offered,
//     left after the newer one expired, waits.
//   - Past that, every key waits a growing pause from the last offer:
//     messageWakeRetryPauses, then the last pause again.
//
// A page read, a helper's statement that its turn did not start, or
// another process starts over at once. A person's turn starts every
// process of the chat over, and its headers record no offer while it runs.
type messageWakeOffers struct {
	mu   sync.Mutex
	rows map[string]messageWakeOffer
}

type messageWakeOffer struct {
	key    string
	top    string
	at     int64
	fresh  int
	missed int
}

// messageWakeRetryPauses are the pauses after an offer that stayed unread.
var messageWakeRetryPauses = []time.Duration{time.Hour, 4 * time.Hour, 24 * time.Hour}

// messageWakeNewOffers is how many new keys wake a chat at once before it
// reads; past it a helper that never reads costs a turn only per pause.
const messageWakeNewOffers = 3

// messageWakeOfferRows bounds the processes held; past it all start over.
const messageWakeOfferRows = 4096

// offer returns the newest and oldest of keys that the headers of binding
// offer to process now, or empty strings, and records the offer.
func (w *messageWakeOffers) offer(binding, process string, keys []string, now time.Time) (string, string) {
	if len(keys) == 0 {
		return "", ""
	}
	newest, oldest := slices.Max(keys), slices.Min(keys)
	at := now.UnixMilli()
	id := binding + "\x00" + process
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.rows == nil || len(w.rows) >= messageWakeOfferRows {
		w.rows = map[string]messageWakeOffer{}
	}
	last, ok := w.rows[id]
	if !ok {
		w.rows[id] = messageWakeOffer{key: newest, top: newest, at: at, fresh: 1}
		return newest, oldest
	}
	if newest > last.top && last.fresh < messageWakeNewOffers {
		w.rows[id] = messageWakeOffer{key: newest, top: newest, at: at, fresh: last.fresh + 1, missed: last.missed}
		return newest, oldest
	}
	since := at - last.at
	if since < messageTurnWakeLease.Milliseconds() {
		if newest == last.key {
			return newest, oldest
		}
		return "", ""
	}
	if since < messageWakeRetryPauses[min(last.missed, len(messageWakeRetryPauses)-1)].Milliseconds() {
		return "", ""
	}
	w.rows[id] = messageWakeOffer{key: newest, top: max(newest, last.top), at: at, fresh: last.fresh, missed: last.missed + 1}
	return newest, oldest
}

// peek returns the newest and oldest of keys without recording an offer.
func (w *messageWakeOffers) peek(keys []string) (string, string) {
	if len(keys) == 0 {
		return "", ""
	}
	return slices.Max(keys), slices.Min(keys)
}

// forget starts the offers of every process of binding over.
func (w *messageWakeOffers) forget(binding string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for id := range w.rows {
		if strings.HasPrefix(id, binding+"\x00") {
			delete(w.rows, id)
		}
	}
}

// read starts process's offers for binding over: its chat's waiting key is
// offered to it at once.
func (w *messageWakeOffers) read(binding, process string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.rows, binding+"\x00"+process)
}
