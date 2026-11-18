package main

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"strings"

	cas "github.com/openabstractions/abstraction-cas/go"
)

// A chat continues its predecessor when the host's own session record says so:
// a transcript's resume, fork or compaction, or a fork recorded in the
// host's session log. The native adapter reads that record and names the
// predecessor in its claim. The runtime then lets the chat's first binding
// take the predecessor's address and waiting messages when:
//   - the predecessor is a chat this store bound for the same account and
//     program, outside any launcher box;
//   - its enrollment receipt is the claiming chat's current Keep;
//   - no other chat has continued it; and
//   - it holds no open inbox (the native caller checks that).
//
// The succession record lives in its own folder, which an earlier runtime
// does not read. The predecessor's own later binding gets its single fresh
// replacement address, so two chats never share one inbox.

const messageChatSuccessionProfile = "messages-chat-succession@1"

var errMessageChatSucceeded = errors.New("messages: chat continued by a later chat")

type messageChatSuccessionRecord struct {
	Profile, Owner, Key, Context, Successor string
}

func (s *messageStore) chatSuccessionPath(recordKey string) string {
	return filepath.Join(s.dir, "successions", "chat-"+recordKey+".json")
}

// chatSucceeded reports whether a later chat continued the chat record at
// recordKey.
func (s *messageStore) chatSucceeded(ctx context.Context, recordKey string) (bool, error) {
	raw, err := cas.ReadLimitContext(ctx, s.chatSuccessionPath(recordKey), messageChatBindingLimit)
	return raw != nil, err
}

// succeededChatKeys lists the record keys a later chat continued. A folder
// that cannot be read lists none and the chats stay listed as they are.
func (s *messageStore) succeededChatKeys() map[string]bool {
	out := map[string]bool{}
	entries, err := os.ReadDir(filepath.Join(s.dir, "successions"))
	if err != nil {
		return out
	}
	for _, entry := range entries {
		if key, ok := strings.CutSuffix(strings.TrimPrefix(entry.Name(), "chat-"), ".json"); ok && !entry.IsDir() {
			out[key] = true
		}
	}
	return out
}

// continuePredecessor runs under the store owner lock for a chat's first
// binding. It returns the predecessor's address when this chat may continue
// it, and the predecessor's chat key, or "" to bind the chat at its own
// address.
func (s *messageStore) continuePredecessor(ctx context.Context, owner, account, program, chat, predecessor, enrollment string) (string, string, error) {
	if predecessor == "" || predecessor == chat || !oasetup.AgentHex(enrollment, 24) {
		return "", "", nil
	}
	key := s.chatKey(account, program, chat)
	for _, own := range []string{key, "replacement-" + key} {
		raw, err := cas.ReadLimitContext(ctx, s.chatBindingPath(own), messageChatBindingLimit)
		if err != nil || raw != nil {
			return "", "", err
		}
	}
	predKey := s.chatKey(account, program, predecessor)
	recordKey := predKey
	raw, err := cas.ReadLimitContext(ctx, s.chatBindingPath("replacement-"+predKey), messageChatBindingLimit)
	if err != nil {
		return "", "", err
	}
	if raw != nil {
		recordKey = "replacement-" + predKey
	} else if raw, err = cas.ReadLimitContext(ctx, s.chatBindingPath(predKey), messageChatBindingLimit); err != nil || raw == nil {
		return "", "", err
	}
	var kept messageChatBindingRecord
	if messageStoredJSON(raw, &kept) != nil || kept.Profile != "messages-chat@1" || kept.Owner != owner ||
		kept.Account != account || kept.Program != program || kept.Chat != predecessor || kept.LauncherBox != "" ||
		!applicationContextName.MatchString(kept.Context) {
		return "", "", nil
	}
	if err := s.checkLauncherBinding(ctx, account, program, kept.Context, ""); err != nil {
		return "", "", nil
	}
	switch err := s.keepChatEnrollment(ctx, owner, recordKey, kept.Context, "", enrollment, false); {
	case errors.Is(err, errMessageChatEnrollmentMissing), errors.Is(err, errMessageChatEnrollmentChanged), errors.Is(err, errMessageChatEnrollmentUnproven):
		return "", "", nil
	case err != nil:
		return "", "", err
	}
	path := s.chatSuccessionPath(recordKey)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return "", "", err
	}
	want := messageChatSuccessionRecord{messageChatSuccessionProfile, owner, recordKey, kept.Context, key}
	continued := false
	err = cas.ChangeLimitContext(ctx, path, messageChatBindingLimit, func(raw []byte) ([]byte, error) {
		if raw != nil {
			var held messageChatSuccessionRecord
			continued = messageStoredJSON(raw, &held) == nil && held == want
			return raw, nil
		}
		continued = true
		return json.Marshal(want)
	})
	if err != nil || !continued {
		return "", "", err
	}
	return kept.Context, predKey, nil
}
