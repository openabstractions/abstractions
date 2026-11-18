package main

import (
	"context"
	"sort"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/nativecli"
)

// inboxPrograms names the receiver programs of inbox for the caller's
// program in account: every program with a chat binding row in that account
// holding the same inbox, oldest first, and the caller's program last. A
// program is added only while the caller's own row holds the inbox, only
// when the inbox was minted for one of the named programs (its chat name, or
// that name's replacement), and never for the program it was minted for,
// which reads its own queue alone. A chat whose inbox no other program holds answers
// the caller's program alone. Messages addressed to any of the programs at
// that inbox are the caller's.
//
// It answers from the held chat records: one map lookup while they are
// current. A chat file that cannot be read answers for no program; a chat
// folder that cannot be listed is an error, and the caller tries again.
func (s *messageStore) inboxPrograms(ctx context.Context, account, program, inbox string) ([]string, error) {
	s.chatsMu.Lock()
	current := s.retainedRead
	var rows []messageChatBindingRecord
	if current {
		if s.inboxHolders == nil {
			holders := map[string][]messageChatBindingRecord{}
			for _, row := range s.retained {
				if row.Chat != "" && row.LauncherBox == "" {
					key := row.Account + "\x00" + row.Context
					holders[key] = append(holders[key], row)
				}
			}
			s.inboxHolders = holders
		}
		rows = s.inboxHolders[account+"\x00"+inbox]
	}
	s.chatsMu.Unlock()
	if !current {
		all, err := s.retainedRecords(ctx)
		if err != nil {
			// The rows are read file by file: a chat file that cannot be read
			// is passed over with one log line, and a row it held can only
			// leave the caller's program alone.
			if all, _, err = s.carryRows(ctx, account); err != nil {
				return nil, err
			}
		}
		for _, row := range all {
			if row.Chat != "" && row.LauncherBox == "" && row.Account == account && row.Context == inbox {
				rows = append(rows, row)
			}
		}
	}
	if len(rows) < 2 {
		return s.launcherInboxPrograms(ctx, account, program, inbox)
	}
	own, minted := false, ""
	for _, row := range rows {
		if row.Program == program || identity.SameSubjectProgram(row.Program, program) {
			own = true
		}
		name := s.chatContextName(account, row.Program, row.Chat)
		if inbox == name || inbox == nativecli.LegacyChatReplacement(name) {
			minted = row.Program
		}
	}
	// The program the inbox was minted for reads its own queue alone; the
	// programs its rows were carried to read that queue beside their own.
	if !own || minted == "" || minted == program || identity.SameSubjectProgram(minted, program) {
		return []string{program}, nil
	}
	others := []messageChatBindingRecord{}
	for _, row := range rows {
		if row.Program != program && !identity.SameSubjectProgram(row.Program, program) {
			others = append(others, row)
		}
	}
	// The program the inbox was minted for came first; the rest follow by
	// their last-seen time.
	sort.SliceStable(others, func(i, j int) bool {
		if (others[i].Program == minted) != (others[j].Program == minted) {
			return others[i].Program == minted
		}
		return others[i].LastSeenUnixMs < others[j].LastSeenUnixMs
	})
	out := []string{}
	for _, row := range others {
		out = append(out, row.Program)
	}
	return append(out, program), nil
}

// inboxProgramCounts reports whether a record addressed to receiver at inbox
// is the caller's: receiver is one of inboxPrograms(account, program, inbox).
func (s *messageStore) inboxProgramCounts(ctx context.Context, account, program, inbox, receiver string) (bool, error) {
	if receiver == program || identity.SameSubjectProgram(receiver, program) {
		return true, nil
	}
	programs, err := s.inboxPrograms(ctx, account, program, inbox)
	if err != nil {
		return false, err
	}
	for _, p := range programs {
		if p == receiver || identity.SameSubjectProgram(p, receiver) {
			return true, nil
		}
	}
	return false, nil
}

// inboxProgramsInclude reports whether any of the receiver programs of inbox
// for program satisfies keep.
func (s *messageStore) inboxProgramsInclude(ctx context.Context, account, program, inbox string, keep func(string) (bool, error)) (bool, error) {
	programs, err := s.inboxPrograms(ctx, account, program, inbox)
	if err != nil {
		return false, err
	}
	for _, p := range programs {
		if ok, err := keep(p); err != nil || ok {
			return ok, err
		}
	}
	return false, nil
}

// sendRecord finds the record of a send by its idempotency key: under the
// sender's own key first, then under the key each other program of the
// sender's inbox gave it. A retry after the sender's app moved then answers
// the first receipt. It returns the key, the sender as that record names it,
// and the record; a record that cannot be read is an error.
func (s *messageStore) sendRecord(ctx context.Context, actor messageActor, idempotencyKey string) (string, messageActor, *messageRecord, error) {
	key := s.key(actor, idempotencyKey)
	r, err := s.readRecord(ctx, key)
	if err != nil || r != nil || actor.Remote != nil || actor.returnContext() == "" {
		return key, actor, r, err
	}
	programs, err := s.inboxPrograms(ctx, actor.Account, actor.Program, actor.returnContext())
	if err != nil {
		return key, actor, nil, err
	}
	for _, p := range programs {
		if p == actor.Program {
			continue
		}
		former := actor
		former.Program = p
		formerKey := s.key(former, idempotencyKey)
		old, err := s.readRecord(ctx, formerKey)
		if err != nil {
			return key, actor, nil, err
		}
		if old != nil && old.ExpiresUnixMs > s.now().UnixMilli() {
			return formerKey, former, old, nil
		}
	}
	return key, actor, nil, nil
}

// inboxReceiverRunning reports whether a process of any receiver program of
// the record's inbox runs.
func (h *applicationsHost) inboxReceiverRunning(ctx context.Context, r *messageRecord) (bool, error) {
	request, err := decodeRetainedMessageRequest(r.Spec)
	if err != nil {
		return false, err
	}
	return h.messages.inboxProgramsInclude(ctx, r.Actor.Account, r.Receiver, request.Context, func(program string) (bool, error) {
		return h.receiverRunning(ctx, program)
	})
}

// launcherInboxPrograms names the receiver programs of a launcher's boxed
// inbox: the program whose roster holds it and the launcher's own program,
// when the launcher keeps the roster of the program its app moved from; the
// caller's program alone otherwise. A caller of the program the roster
// belongs to reads its own queue alone.
func (s *messageStore) launcherInboxPrograms(ctx context.Context, account, program, inbox string) ([]string, error) {
	if !validLauncherContext(inbox) {
		return []string{program}, nil
	}
	former := s.launcherFormerOf(account, program)
	if former == "" {
		return []string{program}, nil
	}
	roster, err := s.launcherRoster(ctx, account, former)
	if err != nil {
		return nil, err
	}
	if _, live := roster.Chats[inbox]; !live {
		if _, retired := roster.Retired[inbox]; !retired {
			return []string{program}, nil
		}
	}
	return []string{former, program}, nil
}
