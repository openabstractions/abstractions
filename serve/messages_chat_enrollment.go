package main

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"path/filepath"
	"time"

	cas "github.com/openabstractions/abstraction-cas/go"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/nativecli"
)

const messageChatEnrollmentProfile = "messages-chat-enrollment@1"

var errMessageChatEnrollmentChanged = errors.New("messages: chat enrollment ended")
var errMessageChatEnrollmentMissing = errors.New("messages: retained chat enrollment absent")
var errMessageChatEnrollmentUnproven = errors.New("messages: retained chat enrollment unproven")

// messageChatAdmission is what a native chat binds under: the current Keep's
// private enrollment identity, when the person kept it, and the host chat this
// binding continues when its InboxOpenChat call names one.
type messageChatAdmission struct {
	Identity    string
	KeptMs      int64
	Predecessor string
}

// legacyChatReadmitted decides a retained chat row that has no enrollment
// receipt. The current Keep re-admits it when the person kept the enrollment
// no later than OA first bound the chat. A chat without a usable start record
// stays unproven and is archived by the caller.
func (s *messageStore) legacyChatReadmitted(ctx context.Context, key string, admission messageChatAdmission) (bool, int64, error) {
	if admission.KeptMs <= 0 || !oasetup.AgentHex(admission.Identity, 24) {
		return false, 0, nil
	}
	started, err := s.readChatStart(ctx, key)
	if errors.Is(err, errMessageChatStartDamaged) {
		return false, 0, nil
	}
	if err != nil {
		return false, 0, err
	}
	return started > 0 && admission.KeptMs <= started, started, nil
}

// messageLauncherRosterSince is no later than the first OA build that wrote a
// boxed launcher roster row (f42f7ee310, 2026-11-30 00:01 +02:00), less a day.
// No launcher row can be older.
var messageLauncherRosterSince = time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC).UnixMilli()

// legacyLauncherChatReadmitted decides a boxed launcher row that has no
// enrollment receipt. Launcher rows carry no start record, so the bound is
// the roster itself: the current Keep re-admits every legacy row when the
// person kept the enrollment before any launcher row could exist. The row's
// verified box custody is checked by the caller.
func legacyLauncherChatReadmitted(admission messageChatAdmission) bool {
	return admission.KeptMs > 0 && oasetup.AgentHex(admission.Identity, 24) && admission.KeptMs <= messageLauncherRosterSince
}

type messageChatEnrollmentRecord struct {
	Profile, Owner, Key, Context, Box, EnrollmentIdentity string
}

func (s *messageStore) chatEnrollmentPath(key string) string {
	return filepath.Join(s.dir, "sequences", "enrollment-"+key+".json")
}

// hasTypedChatEnrollment recognizes an existing typed chat addressed as a
// plain context. The fixed connectors also use typed claims for old rows
// created before enrollment receipts existed.
func (s *messageStore) hasTypedChatEnrollment(ctx context.Context, account, program, canonical string, connector bool) (bool, error) {
	rows, err := s.retainedRecords(ctx)
	if err != nil {
		return false, err
	}
	for _, row := range rows {
		if row.Context == nativecli.LegacyChatReplacement(canonical) && row.Account == account && row.Program == program &&
			row.Chat != "" && s.chatContextName(account, program, row.Chat) == canonical {
			return true, nil
		}
		if row.Context == canonical && row.Account == account && row.Program == program && row.Chat != "" {
			if connector {
				return true, nil
			}
			raw, err := cas.ReadLimitContext(ctx, s.chatEnrollmentPath(s.chatRecordKey(row)), messageChatBindingLimit)
			if err != nil || raw != nil {
				return raw != nil, err
			}
		}
	}
	return false, nil
}

// keepChatEnrollment binds the first authenticated enrollment to one chat
// occurrence under the Messages owner lock. An interrupted association can
// retry its receipt. A different enrollment cannot overwrite that receipt.
func (s *messageStore) keepChatEnrollment(ctx context.Context, owner, key, canonical, box, enrollment string, first bool) error {
	if enrollment == "" {
		return nil
	}
	if !oasetup.AgentHex(enrollment, 24) {
		return errMessageChatEnrollmentUnproven
	}
	want := messageChatEnrollmentRecord{messageChatEnrollmentProfile, owner, key, canonical, box, enrollment}
	return cas.ChangeLimitContext(ctx, s.chatEnrollmentPath(key), messageChatBindingLimit, func(raw []byte) ([]byte, error) {
		if raw == nil {
			if !first {
				return nil, errMessageChatEnrollmentMissing
			}
			return json.Marshal(want)
		}
		var kept messageChatEnrollmentRecord
		if err := messageStoredJSON(raw, &kept); err != nil ||
			kept.Profile != want.Profile || kept.Owner != want.Owner || kept.Key != want.Key ||
			kept.Context != want.Context || kept.Box != want.Box || !oasetup.AgentHex(kept.EnrollmentIdentity, 24) {
			return nil, errMessageChatEnrollmentUnproven
		}
		if kept.EnrollmentIdentity != enrollment {
			return nil, errMessageChatEnrollmentChanged
		}
		return raw, nil
	})
}
