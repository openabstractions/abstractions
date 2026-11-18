package main

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"path/filepath"

	cas "github.com/openabstractions/abstraction-cas/go"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/nativecli"
)

const launcherReplacementsProfile = "messages-launcher-replacements@1"

type launcherReplacement struct {
	Enrollment string
	Chat       messageLauncherChat
	Retired    bool
	Pending    bool
}

type launcherReplacements struct {
	Profile, Owner, Account, Program string
	Entries                          map[string]launcherReplacement
}

func (s *messageStore) launcherReplacementsPath(account, program string) string {
	return filepath.Join(s.dir, "sequences", "launcher-replacements-"+messageDigest(account+"\x00"+program)+".json")
}

func (s *messageStore) readLauncherRoster(ctx context.Context, raw []byte, account, program string) (messageLauncherRoster, error) {
	roster, err := s.decodeLauncherRoster(raw, account, program)
	if err != nil {
		return roster, err
	}
	data, err := cas.ReadLimitContext(ctx, s.launcherReplacementsPath(account, program), messageLauncherRosterLimit)
	if err != nil || data == nil {
		return roster, err
	}
	var kept launcherReplacements
	if messageStoredJSON(data, &kept) != nil || kept.Profile != launcherReplacementsProfile ||
		kept.Owner != roster.Owner || kept.Account != account || kept.Program != program || kept.Entries == nil {
		return roster, errMessageChatEnrollmentUnproven
	}
	roster.replacements = kept.Entries
	for name, entry := range kept.Entries {
		chat := entry.Chat
		original := s.chatContextName(account, program, chat.VendorChat)
		legacy, live := roster.Chats[original]
		archived, retired := roster.Retired[original]
		if name != nativecli.LegacyChatReplacement(original) || !oasetup.AgentHex(entry.Enrollment, 24) ||
			!validLauncherChat(chat) || entry.Pending && !entry.Retired ||
			live && (legacy.Box != chat.Box || legacy.VendorChat != chat.VendorChat) ||
			retired && archived.Box != chat.Box || !live && !retired {
			return roster, errMessageChatEnrollmentUnproven
		}
		if _, exists := roster.Chats[name]; exists {
			return roster, errMessageRosterConflict
		}
		if _, exists := roster.Retired[name]; exists {
			return roster, errMessageRosterConflict
		}
		roster.sealReplacements = roster.sealReplacements || live
		delete(roster.Chats, original)
		roster.Retired[original] = messageRetiredLauncherChat{Box: chat.Box, Pending: archived.Pending}
		if entry.Retired {
			roster.Retired[name] = messageRetiredLauncherChat{Box: chat.Box, Pending: entry.Pending}
		} else {
			roster.Chats[name] = chat
		}
	}
	counts := map[string]int{}
	for _, row := range roster.Chats {
		counts[row.Box]++
		if counts[row.Box] > messageLauncherChatLimit {
			return roster, errMessageRosterFull
		}
	}
	return roster, nil
}

// The v1 roster publishes only the original terminal locator. The private
// receipt holds the replacement's exact lineage and live or retired state.
// Writing it first is retry-safe: a v1 original still live after interruption
// projects as retired as soon as the receipt exists.
func (s *messageStore) writeLauncherRoster(ctx context.Context, roster messageLauncherRoster) ([]byte, error) {
	for name, entry := range roster.replacements {
		if row, live := roster.Chats[name]; live {
			entry.Chat, entry.Retired, entry.Pending = row, false, false
		} else if row, retired := roster.Retired[name]; retired {
			entry.Retired, entry.Pending = true, row.Pending
		} else {
			return nil, errors.New("messages: replacement roster custody lost")
		}
		roster.replacements[name] = entry
		delete(roster.Chats, name)
		delete(roster.Retired, name)
	}
	raw, err := json.Marshal(roster)
	if err != nil {
		return nil, err
	}
	if len(raw) > messageLauncherRosterLimit {
		return nil, errMessageRosterFull
	}
	if len(roster.replacements) != 0 {
		kept := launcherReplacements{launcherReplacementsProfile, roster.Owner, roster.Account, roster.Program, roster.replacements}
		path := s.launcherReplacementsPath(roster.Account, roster.Program)
		if err := cas.ChangeLimitContext(ctx, path, messageLauncherRosterLimit, func([]byte) ([]byte, error) {
			return json.Marshal(kept)
		}); err != nil {
			return nil, err
		}
	}
	return raw, nil
}

func (r messageLauncherRoster) checkReplacementEnrollment(name, enrollment string) error {
	if receipt, exists := r.replacements[name]; exists && receipt.Enrollment != enrollment {
		return errMessageChatEnrollmentChanged
	}
	return nil
}
