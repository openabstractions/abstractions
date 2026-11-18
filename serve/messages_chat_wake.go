package main

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"

	cas "github.com/openabstractions/abstraction-cas/go"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// The runtime decides each wake. A chat's record holds the newest wake key a wake covered. Its
// headers offer a wake only for an unread message newer than that key, so an
// idle chat gets one wake per new message, and no integration keeps a
// high-water mark, ledger or held pointer of its own.
type messageChatWake struct {
	Profile string
	Woken   string
	// Blocked names why the chat cannot be woken now: wake_unsupported
	// while its program has no way to start a turn. A successful wake
	// clears it.
	Blocked msg.WakeBlocked `json:",omitempty"`
}

const messageChatWakeProfile = "messages-chat-wake@1"

func (s *messageStore) chatWakePath(account, receiver, contextName string) string {
	return filepath.Join(s.dir, "cursors", messageDigest(account+"\x00"+receiver+"\x00"+contextName)+"-wake.json")
}

// chatWoken is the newest wake key a wake covered for this chat. A missing
// or unreadable record covers nothing: the chat may get one more wake.
func (s *messageStore) chatWoken(ctx context.Context, account, receiver, contextName string) string {
	raw, err := cas.ReadLimitContext(ctx, s.chatWakePath(account, receiver, contextName), 1024)
	if err != nil || raw == nil {
		return ""
	}
	var w messageChatWake
	if messageStoredJSON(raw, &w) != nil || w.Profile != messageChatWakeProfile {
		return ""
	}
	return w.Woken
}

// recordChatWake records that a wake covering this key reached the chat. The
// record only moves forward; an unreadable one is replaced.
func (s *messageStore) recordChatWake(ctx context.Context, account, receiver, contextName, wake string) error {
	if wake == "" {
		return nil
	}
	err := cas.ChangeLimitContext(ctx, s.chatWakePath(account, receiver, contextName), 1024, func(raw []byte) ([]byte, error) {
		var w messageChatWake
		if raw != nil && messageStoredJSON(raw, &w) == nil && w.Profile == messageChatWakeProfile && w.Woken >= wake {
			return raw, nil
		}
		next := messageChatWake{Profile: messageChatWakeProfile, Woken: wake}
		if raw != nil && messageStoredJSON(raw, &w) == nil && w.Profile == messageChatWakeProfile {
			next.Blocked = w.Blocked
		}
		return json.Marshal(next)
	})
	if errors.Is(err, cas.ErrNoValue) {
		return nil
	}
	return err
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
