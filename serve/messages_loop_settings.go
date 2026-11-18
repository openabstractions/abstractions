package main

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"log/slog"
	"os"
	"path/filepath"

	cas "github.com/openabstractions/abstraction-cas/go"
)

const (
	messageLoopSettingsFile  = "loop-settings.json"
	messageLoopSettingsBytes = 256 << 10
	messageLoopOverrideLimit = 64 * 65 / 2 // At most 64 enrolled programs.
)

var (
	errMessageLoopSettingsInvalid = errors.New("messages: invalid reply loop settings")
	errMessageLoopSettingsChanged = errors.New("messages: reply loop settings changed")
)

// messageLoopSettings keeps the default and every exact pair override in the
// same conditional-write record. Zero is a threshold value for Off. Removing
// a pair entry makes it inherit the global setting.
type messageLoopSettings struct {
	Replies int            `json:"messages_loop_replies"`
	Pairs   map[string]int `json:"pairs,omitempty"`
}

func messageLoopPairIDValid(pair string) bool {
	return len(pair) == 64 && oasetup.AgentHex(pair, 32)
}

func messageLoopSettingsFromBytes(raw []byte) (messageLoopSettings, error) {
	if raw == nil {
		return messageLoopSettings{Replies: messageLoopDefault, Pairs: map[string]int{}}, nil
	}
	var stored struct {
		Replies *int           `json:"messages_loop_replies"`
		Pairs   map[string]int `json:"pairs,omitempty"`
	}
	if err := messageStoredJSON(raw, &stored); err != nil || stored.Replies == nil ||
		!validMessageLoopLimit(*stored.Replies) || len(stored.Pairs) > messageLoopOverrideLimit {
		return messageLoopSettings{}, errMessageLoopSettingsInvalid
	}
	for pair, limit := range stored.Pairs {
		if !messageLoopPairIDValid(pair) || !validMessageLoopLimit(limit) {
			return messageLoopSettings{}, errMessageLoopSettingsInvalid
		}
	}
	if stored.Pairs == nil {
		stored.Pairs = map[string]int{}
	}
	return messageLoopSettings{Replies: *stored.Replies, Pairs: stored.Pairs}, nil
}

func (s *messageStore) messageLoopSettingsPath() string {
	return filepath.Join(s.dir, messageLoopSettingsFile)
}

func (s *messageStore) readMessageLoopSettings(ctx context.Context) (messageLoopSettings, string, error) {
	path := s.messageLoopSettingsPath()
	read := func() (messageLoopSettings, string, error) {
		raw, err := cas.ReadLimitContext(ctx, path, messageLoopSettingsBytes)
		if err != nil {
			return messageLoopSettings{}, "", err
		}
		settings, err := messageLoopSettingsFromBytes(raw)
		return settings, messageDigest(string(raw)), err
	}
	malformed := func(err error) bool {
		return errors.Is(err, cas.ErrTooLarge) || errors.Is(err, errMessageLoopSettingsInvalid)
	}
	settings, revision, err := read()
	if !malformed(err) {
		return settings, revision, err
	}
	// Recheck while holding the same lock as a Panel edit. Concurrent readers
	// cannot quarantine a valid repair or log the same damaged record twice.
	release, err := cas.LockContext(ctx, path, false)
	if err != nil {
		return messageLoopSettings{}, "", err
	}
	defer release()
	settings, revision, err = read()
	if !malformed(err) {
		return settings, revision, err
	}
	if err = ctx.Err(); err != nil {
		return messageLoopSettings{}, "", err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return messageLoopSettings{}, "", err
	}
	if !info.Mode().IsRegular() {
		return messageLoopSettings{}, "", errMessageLoopSettingsInvalid
	}
	invalid := path + ".invalid"
	if _, err = os.Lstat(invalid); err == nil {
		suffix, err := applicationToken()
		if err != nil {
			return messageLoopSettings{}, "", err
		}
		invalid = path + "." + suffix + ".invalid"
	} else if !errors.Is(err, os.ErrNotExist) {
		return messageLoopSettings{}, "", err
	}
	if err = os.Rename(path, invalid); err != nil {
		return messageLoopSettings{}, "", err
	}
	slog.Warn("Malformed reply loop settings moved aside; using the default", "file", filepath.Base(invalid))
	return read()
}

func (s *messageStore) configuredMessageLoopLimit(ctx context.Context, pair string) (int, error) {
	settings, _, err := s.readMessageLoopSettings(ctx)
	if err != nil {
		return 0, err
	}
	if limit, overridden := settings.Pairs[pair]; overridden {
		return limit, nil
	}
	return settings.Replies, nil
}

// replaceMessageLoopSetting is called only after the native person operator
// admits the edit and resolves a pair from runtime-owned evidence.
func (s *messageStore) replaceMessageLoopSetting(ctx context.Context, revision, pair string, replies *int, admit func() error) error {
	if !messageLoopPairIDValid(revision) || pair == "" && replies == nil || pair != "" && !messageLoopPairIDValid(pair) ||
		replies != nil && !validMessageLoopLimit(*replies) {
		return errMessageLoopSettingsInvalid
	}
	return cas.ChangeLimitContext(ctx, s.messageLoopSettingsPath(), messageLoopSettingsBytes, func(raw []byte) ([]byte, error) {
		if messageDigest(string(raw)) != revision {
			return nil, errMessageLoopSettingsChanged
		}
		settings, err := messageLoopSettingsFromBytes(raw)
		if err != nil {
			return nil, err
		}
		switch {
		case pair == "":
			settings.Replies = *replies
		case replies == nil:
			delete(settings.Pairs, pair)
		default:
			settings.Pairs[pair] = *replies
		}
		if len(settings.Pairs) > messageLoopOverrideLimit {
			return nil, errMessageLoopSettingsInvalid
		}
		if err := admit(); err != nil {
			return nil, err
		}
		return json.Marshal(settings)
	})
}
