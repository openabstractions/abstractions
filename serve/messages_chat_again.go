package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"

	cas "github.com/openabstractions/abstraction-cas/go"
)

// messageChatAgain counts a chat's consecutive wakes that started no turn,
// answered busy or not_started. Its own file keeps the chat wake record and
// the message records as earlier runtimes read them.
type messageChatAgain struct {
	Profile string
	// Waits is the number of consecutive wakes that started no turn since
	// the last reset; the gap before the next wake doubles with it.
	Waits int `json:",omitempty"`
	// Latest is the acceptance time (Unix ms) of the newest message a
	// counted wake was for. A wake for a newer message counts from one.
	Latest int64 `json:",omitempty"`
	// NotStarted is set while the chat's last wake answered not_started.
	NotStarted bool `json:",omitempty"`
}

const messageChatAgainProfile = "messages-chat-again@1"

func (s *messageStore) chatAgainPath(account, receiver, contextName string) string {
	return filepath.Join(s.dir, "cursors", messageDigest(account+"\x00"+receiver+"\x00"+contextName)+"-again.json")
}

// readChatAgain reads a chat's count. A missing or unreadable record counts
// nothing.
func readChatAgain(raw []byte) messageChatAgain {
	var w messageChatAgain
	if raw == nil || messageStoredJSON(raw, &w) != nil || w.Profile != messageChatAgainProfile {
		return messageChatAgain{Profile: messageChatAgainProfile}
	}
	return w
}

func (s *messageStore) changeChatAgain(ctx context.Context, account, receiver, contextName string, edit func(*messageChatAgain)) (messageChatAgain, error) {
	var out messageChatAgain
	err := cas.ChangeLimitContext(ctx, s.chatAgainPath(account, receiver, contextName), 1024, func(raw []byte) ([]byte, error) {
		w := readChatAgain(raw)
		before := w
		edit(&w)
		out = w
		if raw != nil && w == before {
			return raw, nil
		}
		return json.Marshal(w)
	})
	if errors.Is(err, cas.ErrNoValue) {
		err = nil
	}
	return out, err
}

// countChatNoTurn counts one wake for a message accepted at acceptedAt that
// started no turn, and returns the chat's consecutive count.
func (s *messageStore) countChatNoTurn(ctx context.Context, account, receiver, contextName string, acceptedAt int64, notStarted bool) (int, error) {
	w, err := s.changeChatAgain(ctx, account, receiver, contextName, func(w *messageChatAgain) {
		if acceptedAt > w.Latest {
			w.Waits, w.Latest = 0, acceptedAt
		}
		w.Waits++
		w.NotStarted = notStarted
	})
	return max(w.Waits, 1), err
}

// resetChatWaits starts the chat's gap again from its first step after a
// presence change of its program. The chat keeps its not_started mark until
// a wake is accepted.
func (s *messageStore) resetChatWaits(ctx context.Context, account, receiver, contextName string) error {
	_, err := s.changeChatAgain(ctx, account, receiver, contextName, func(w *messageChatAgain) { w.Waits = 0 })
	return err
}

// clearChatAgain ends the count and the mark after an accepted wake by
// removing the chat's file; a missing file counts nothing.
func (s *messageStore) clearChatAgain(ctx context.Context, account, receiver, contextName string) error {
	path := s.chatAgainPath(account, receiver, contextName)
	raw, err := cas.ReadLimitContext(ctx, path, 1024)
	if err != nil || raw == nil {
		return err
	}
	return cas.Remove(path, raw)
}

// chatNotStarted reports whether the chat's last wake answered not_started.
func (s *messageStore) chatNotStarted(ctx context.Context, account, receiver, contextName string) bool {
	raw, err := cas.ReadLimitContext(ctx, s.chatAgainPath(account, receiver, contextName), 1024)
	if err != nil {
		return false
	}
	return readChatAgain(raw).NotStarted
}

// startAtPresenceChange decides a waiting woken start again at once when
// its program's presence changed and the chat's last wakes started no turn.
// The chat's gap then starts again from its first step. A start that waits
// after ended turns keeps its time. Wakes whose helper did not get ready
// start at once and count from their first step, once until a wake reaches
// the helper, so a helper that announces itself and fails again stays at
// its gap.
func (h *applicationsHost) startAtPresenceChange(id messageExpiryIdentity) {
	ctx, cancel := context.WithTimeout(h.ctx, decisionBudget)
	defer cancel()
	r, err := h.messages.readRecord(ctx, id.key)
	if err != nil || r == nil || r.Token != id.token || r.Start == nil || r.Start.State != "unknown" || r.Start.Again <= h.messages.now().UnixMilli() {
		return
	}
	if r.Start.Unreached > 0 {
		if r.Start.PresenceRetried {
			return
		}
		if err := h.settleMessageStart(ctx, id.key, r, func(start *messageStartAttempt) {
			start.Again, start.Unreached, start.PresenceRetried = h.messages.now().UnixMilli(), 0, true
		}); err != nil && h.report != nil {
			h.report(err)
		}
		return
	}
	request, err := decodeRetainedMessageRequest(r.Spec)
	if err != nil || !messageCanonicalChatContext(request.Context) {
		return
	}
	receiving := messageStateReceiver(r, request)
	raw, err := cas.ReadLimitContext(ctx, h.messages.chatAgainPath(receiving.Account, receiving.Program, receiving.Context), 1024)
	if err != nil || readChatAgain(raw).Waits == 0 {
		return
	}
	if err := h.messages.resetChatWaits(ctx, receiving.Account, receiving.Program, receiving.Context); err != nil && h.report != nil {
		h.report(fmt.Errorf("messages: chat wake count: %w", err))
	}
	if err := h.settleMessageStart(ctx, id.key, r, func(start *messageStartAttempt) { start.Again = h.messages.now().UnixMilli() }); err != nil && h.report != nil {
		h.report(err)
	}
}
