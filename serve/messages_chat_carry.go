package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"

	cas "github.com/openabstractions/abstraction-cas/go"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/nativecli"
)

// carryChats gives program to the retained chats program from holds in
// account, when an app's name moved from one to the other. Each carried chat
// gets a row under to that keeps the source row's inbox, title, launch facts
// and last-seen time, its enrollment receipt with the same Keep identity, and
// its start record. Every write is create-if-absent and the binding is
// written last, so a reader sees a carried row only when it is complete. The
// source's files stay as they are, and a row already present under to stays.
// A file that cannot be read is passed over with one log line, and only the
// chats it holds stay where they are; a later carry by the person's Keep
// takes them once it can be read.
func (s *messageStore) carryChats(ctx context.Context, account, from, to string) error {
	rows, _, err := s.carryRows(ctx, account)
	if err != nil {
		return fmt.Errorf("messages: chats of %s not carried: %w", from, err)
	}
	_, err = s.carryRowsWhere(ctx, rows, account, from, to, nil)
	return err
}

// carryRows reads the retained chat rows of account for a carry. A row file
// that cannot be read, or that this store did not write, is passed over and
// named in the result; only a folder that cannot be listed is an error.
func (s *messageStore) carryRows(ctx context.Context, account string) ([]messageChatBindingRecord, []string, error) {
	if err := s.verifyMessageStoreOwner(ctx); err != nil {
		return nil, nil, err
	}
	folder := filepath.Join(s.dir, "sequences")
	entries, err := os.ReadDir(folder)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	var rows []messageChatBindingRecord
	var skipped []string
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".json") || !strings.HasPrefix(name, "chat-") && !strings.HasPrefix(name, "replacement-") {
			continue
		}
		path := filepath.Join(folder, name)
		raw, err := cas.ReadLimitContext(ctx, path, messageChatBindingLimit)
		if err == nil && raw == nil {
			continue
		}
		var kept messageChatBindingRecord
		if err == nil {
			err = messageStoredJSON(raw, &kept)
		}
		if err == nil && (kept.Profile != "messages-chat@1" || kept.Owner != s.ownerNonce || !applicationContextName.MatchString(kept.Context) ||
			kept.Chat != "" && name != filepath.Base(s.chatBindingPath(s.chatRecordKey(kept)))) {
			err = errors.New("the store did not write it")
		}
		if err != nil {
			s.passOverCarryFile(&skipped, path, err)
			continue
		}
		s.carryFileRead(path)
		if kept.Account == account && kept.Chat != "" && kept.LauncherBox == "" {
			rows = append(rows, kept)
		}
	}
	return rows, skipped, nil
}

// passOverCarryFile names path among the files a carry passed over and logs
// it once, until it is read again.
func (s *messageStore) passOverCarryFile(skipped *[]string, path string, err error) {
	*skipped = append(*skipped, path)
	if _, logged := s.carryPassedOver.LoadOrStore(path, true); !logged {
		log.Printf("messages: %s cannot be read; the chats it holds stay with their program until it can: %v", filepath.Base(path), err)
	}
}

// carryFileRead forgets that path was passed over.
func (s *messageStore) carryFileRead(path string) {
	s.carryPassedOver.Delete(path)
}

// carryRowsWhere carries the rows of program from among rows to program to,
// the rows keep admits; nil admits all. keep sees the source row and its
// receipt identity, "" when it has none. It returns the files it passed over.
func (s *messageStore) carryRowsWhere(ctx context.Context, rows []messageChatBindingRecord, account, from, to string, keep func(messageChatBindingRecord, string) bool) ([]string, error) {
	from, to = identity.NormalizeSubjectProgram(from), identity.NormalizeSubjectProgram(to)
	if account == "" || from == "" || to == "" {
		return nil, errors.New("messages: chat carry missing its account or programs")
	}
	if identity.SameSubjectProgram(from, to) {
		return nil, nil
	}
	var skipped []string
	// One row per chat: a replaced chat carries its replacement, the live row.
	// A chat whose replacement file was passed over stays with its program.
	chats := map[string]messageChatBindingRecord{}
	unread := map[string]bool{}
	for _, row := range rows {
		if !identity.SameSubjectProgram(row.Program, from) {
			continue
		}
		if _, passed := s.carryPassedOver.Load(s.chatBindingPath("replacement-" + s.chatKey(row.Account, row.Program, row.Chat))); passed {
			unread[row.Chat] = true
			continue
		}
		recordKey := s.chatRecordKey(row)
		succeeded, err := s.chatSucceeded(ctx, recordKey)
		if err != nil {
			s.passOverCarryFile(&skipped, s.chatSuccessionPath(recordKey), err)
			continue
		}
		if succeeded {
			continue
		}
		replacement := row.Context == nativecli.LegacyChatReplacement(s.chatContextName(account, row.Program, row.Chat))
		if held, ok := chats[row.Chat]; ok && !replacement && held.Context != row.Context {
			continue
		}
		chats[row.Chat] = row
	}
	carried := 0
	for _, row := range chats {
		if unread[row.Chat] {
			continue
		}
		recordKey := s.chatRecordKey(row)
		receipt, err := s.readChatReceipt(ctx, recordKey)
		if err != nil {
			s.passOverCarryFile(&skipped, s.chatEnrollmentPath(recordKey), err)
			continue
		}
		if keep != nil && !keep(row, receipt.EnrollmentIdentity) {
			continue
		}
		wrote, err := s.carryChat(ctx, row, receipt, to, &skipped)
		if err != nil {
			return skipped, fmt.Errorf("messages: chats of %s not carried: %w", from, err)
		}
		if wrote {
			carried++
		}
	}
	if carried > 0 {
		s.forgetRetained()
		log.Printf("messages: %d retained chats carried to the app's new program", carried)
	}
	return skipped, nil
}

// readChatReceipt is the enrollment receipt of a chat record, the zero
// record when it has none. A receipt that exists and cannot be read is an
// error.
func (s *messageStore) readChatReceipt(ctx context.Context, recordKey string) (messageChatEnrollmentRecord, error) {
	var kept messageChatEnrollmentRecord
	raw, err := cas.ReadLimitContext(ctx, s.chatEnrollmentPath(recordKey), messageChatBindingLimit)
	if err != nil || raw == nil {
		return kept, err
	}
	if err := messageStoredJSON(raw, &kept); err != nil {
		return kept, err
	}
	if kept.Profile != messageChatEnrollmentProfile || kept.Owner != s.ownerNonce || kept.Key != recordKey || !oasetup.AgentHex(kept.EnrollmentIdentity, 24) {
		return kept, errMessageChatEnrollmentUnproven
	}
	return kept, nil
}

// carryFileError names a file a carry could not read.
type carryFileError struct {
	path string
	err  error
}

func (e carryFileError) Error() string { return e.path + ": " + e.err.Error() }

func (e carryFileError) Unwrap() error { return e.err }

// carryChat writes row's start record, receipt and binding under to, each
// only where none exists. It reports whether it wrote the binding.
func (s *messageStore) carryChat(ctx context.Context, row messageChatBindingRecord, receipt messageChatEnrollmentRecord, to string, skipped *[]string) (bool, error) {
	key := s.chatKey(row.Account, to, row.Chat)
	present, err := cas.ReadLimitContext(ctx, s.chatBindingPath(key), messageChatBindingLimit)
	if err != nil {
		return false, err
	}
	if present != nil {
		var held messageChatBindingRecord
		if err := messageStoredJSON(present, &held); err != nil {
			return false, err
		}
		if held.Context != row.Context {
			log.Printf("messages: a chat of the app already has a binding under its new program; it keeps inbox %s, and the messages still waiting in %s end", held.Context, row.Context)
			if err := s.endWaitingInFormerInbox(ctx, row.Account, row.Program, row.Context); err != nil {
				var unread carryFileError
				if !errors.As(err, &unread) {
					return false, err
				}
				s.passOverCarryFile(skipped, unread.path, unread.err)
			}
		}
		return false, nil
	}
	sourceKey := s.chatRecordKey(row)
	started, err := s.readChatStart(ctx, sourceKey)
	if err != nil && !errors.Is(err, errMessageChatStartDamaged) {
		return false, err
	}
	if started > 0 {
		if err := s.createIfAbsent(ctx, s.chatStartPath(key), messageChatStartLimit, messageChatStartRecord{Profile: messageChatStartProfile, StartedUnixMs: started}); err != nil {
			return false, err
		}
	}
	if receipt.Profile != "" {
		carried := receipt
		carried.Key = key
		if err := s.createIfAbsent(ctx, s.chatEnrollmentPath(key), messageChatBindingLimit, carried); err != nil {
			return false, err
		}
	}
	binding := row
	binding.Program = to
	binding.Archived = false
	wrote := false
	err = s.changeOwner(ctx, func(owner *messageStoreOwner) error {
		if binding.Owner != owner.Nonce {
			return errors.New("messages: store owner changed")
		}
		return cas.ChangeLimitContext(ctx, s.chatBindingPath(key), messageChatBindingLimit, func(raw []byte) ([]byte, error) {
			if raw != nil {
				return raw, nil
			}
			wrote = true
			s.chatWrites.Add(1)
			return json.Marshal(binding)
		})
	})
	return wrote, err
}

// createIfAbsent writes value at path when no file is there.
func (s *messageStore) createIfAbsent(ctx context.Context, path string, limit int64, value any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	return cas.ChangeLimitContext(ctx, path, limit, func(raw []byte) ([]byte, error) {
		if raw != nil {
			return raw, nil
		}
		return json.Marshal(value)
	})
}

// carryChatsByKeep gives to the retained chats in account whose enrollment
// receipt names the Keep identity the person gave the app now at to. Rows of
// a registered program, rows without a receipt and rows of another account
// stay where they are. A launcher at to then keeps the roster those receipts
// prove. It returns the files it passed over; only a folder that cannot be
// listed is an error.
func (s *messageStore) carryChatsByKeep(ctx context.Context, account, to, keptIdentity string, registered func(string) bool) ([]string, error) {
	if !oasetup.AgentHex(keptIdentity, 24) {
		return nil, nil
	}
	rows, skipped, err := s.carryRows(ctx, account)
	if err != nil {
		return nil, fmt.Errorf("messages: chats kept for %s not carried: %w", to, err)
	}
	seen := map[string]bool{}
	for _, row := range rows {
		program := identity.NormalizeSubjectProgram(row.Program)
		if seen[program] || identity.SameSubjectProgram(program, to) || registered(program) {
			continue
		}
		seen[program] = true
		passed, err := s.carryRowsWhere(ctx, rows, account, program, to, func(_ messageChatBindingRecord, receipt string) bool {
			return receipt == keptIdentity
		})
		skipped = append(skipped, passed...)
		if err != nil {
			return skipped, err
		}
	}
	passed, err := s.adoptFormerLauncherRoster(ctx, account, to, keptIdentity, registered)
	return append(skipped, passed...), err
}

// endWaitingInFormerInbox ends each unexpired message still waiting in
// program's inbox as undelivered, context closed, and tells its sender. A
// message already shown on the inbox's live page, or delivered, keeps its
// state; a repeat finds nothing left to end. A cursor, queue or record that
// cannot be read is a carryFileError naming its file.
func (s *messageStore) endWaitingInFormerInbox(ctx context.Context, account, program, inbox string) error {
	cursor := s.deliveryPath(account, program, inbox)
	raw, err := cas.ReadLimitContext(ctx, cursor, messageDeliveryLimit)
	if err == nil {
		var d messageDelivery
		if d, err = readMessageDelivery(raw); err == nil {
			return s.endWaitingQueues(ctx, account, program, inbox, d)
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return carryFileError{cursor, err}
}

// endWaitingQueues ends the messages of program's inbox queues that the
// cursor d does not show.
func (s *messageStore) endWaitingQueues(ctx context.Context, account, program, inbox string, d messageDelivery) error {
	shown := map[string]bool{}
	for _, ref := range d.Pointers {
		shown[ref.Key+"\x00"+ref.Token] = true
	}
	for _, path := range []string{s.queuePath(account, program, inbox), s.heldQueuePath(account, program, inbox)} {
		err := cas.ChangeLimitContext(ctx, path, 64<<10, func(raw []byte) ([]byte, error) {
			q, err := readMessageQueue(raw)
			if err != nil {
				return nil, carryFileError{path, err}
			}
			if raw == nil {
				return raw, nil
			}
			kept := q.Pointers[:0]
			for _, ref := range q.Pointers {
				if shown[ref.Key+"\x00"+ref.Token] {
					kept = append(kept, ref)
					continue
				}
				record, err := s.recordForPointer(ctx, ref)
				if err != nil {
					if ctx.Err() == nil {
						err = carryFileError{s.recordPath(ref.Key), err}
					}
					return nil, err
				}
				if record == nil && ref.Pending && ref.ExpiresUnixMs > s.now().UnixMilli() {
					// A send still being accepted stays for its own end.
					kept = append(kept, ref)
					continue
				}
				if record == nil || record.Token != ref.Token || record.ExpiresUnixMs <= s.now().UnixMilli() {
					continue
				}
				if err := s.finishDelivery(ctx, ref.Key, ref.Token, msg.DeliveryUndelivered, msg.UndeliveredReasonContextClosed); err != nil {
					return nil, err
				}
			}
			q.Pointers = kept
			return json.Marshal(q)
		})
		if err != nil {
			return err
		}
	}
	return nil
}
