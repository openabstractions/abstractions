package main

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io/fs"
	"log"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	cas "github.com/openabstractions/abstraction-cas/go"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/nativecli"
)

const (
	messageLauncherRosterProfile = "messages-launcher-roster@1"
	messageLauncherRosterLimit   = 1 << 20
	messageLauncherChatLimit     = 512
)

type messageLauncherRoster struct {
	Profile, Owner, Account, Program string
	Chats                            map[string]messageLauncherChat
	// Retired keeps the exact canonical key boxed even after its queue drains
	// and even if no helper ever bound it. A different box cannot reuse it.
	Retired          map[string]messageRetiredLauncherChat
	replacements     map[string]launcherReplacement
	sealReplacements bool
}

type messageLauncherChat struct {
	VendorChat, Title, Box string
	Seen                   int64
}

type messageRetiredLauncherChat struct {
	Box     string
	Pending bool
}

// messageRetainedChat carries vendor data, separate from the proven box and
// kept helper program supplied by the runtime owner of the launcher proof.
type messageRetainedChat struct {
	VendorChat, Title string
}

var errMessageRosterConflict = errors.New("messages: retained chat belongs to another verified launcher")
var errMessageRosterFull = errors.New("messages: retained chat roster is full")
var errMessageRosterPending = errors.New("messages: retired chat queue still settling")
var errMessageChatRetired = errors.New("messages: launcher no longer retains this chat")

func (s *messageStore) launcherRosterPath(account, program string) string {
	return filepath.Join(s.dir, "sequences", "launcher-"+messageDigest(account+"\x00"+program)+".json")
}

func (s *messageStore) decodeLauncherRoster(raw []byte, account, program string) (messageLauncherRoster, error) {
	var row messageLauncherRoster
	if raw == nil {
		return messageLauncherRoster{Profile: messageLauncherRosterProfile, Owner: s.ownerNonce,
			Account: account, Program: program, Chats: map[string]messageLauncherChat{},
			Retired: map[string]messageRetiredLauncherChat{}}, nil
	}
	if messageStoredJSON(raw, &row) != nil || row.Profile != messageLauncherRosterProfile || row.Owner != s.ownerNonce ||
		row.Account != account || row.Program != program || row.Chats == nil || row.Retired == nil {
		return row, errors.New("messages: invalid launcher roster")
	}
	counts := map[string]int{}
	for name, chat := range row.Chats {
		counts[chat.Box]++
		if counts[chat.Box] > messageLauncherChatLimit || !validLauncherChat(chat) ||
			name != s.chatContextName(account, program, chat.VendorChat) {
			return row, errors.New("messages: invalid retained chat")
		}
	}
	for name, chat := range row.Retired {
		if _, live := row.Chats[name]; live || !validLauncherContext(name) || !identity.ValidOneBoxSubject(chat.Box) {
			return row, errors.New("messages: invalid retired chat custody")
		}
	}
	return row, nil
}

func validLauncherChat(chat messageLauncherChat) bool {
	return validLauncherChatID(chat.VendorChat) && identity.ValidOneBoxSubject(chat.Box) &&
		chat.Title == nativeMessageHeader(chat.Title) && len(chat.Title) <= 256 && chat.Seen > 0
}

func validLauncherChatID(chat string) bool {
	if len(chat) < 1 || len(chat) > 128 || !utf8.ValidString(chat) {
		return false
	}
	for _, r := range chat {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func validLauncherContext(name string) bool {
	return messageCanonicalChatContext(name) && oasetup.AgentHex(name[len("chat-"):], 24)
}

func (s *messageStore) launcherRoster(ctx context.Context, account, program string) (messageLauncherRoster, error) {
	raw, err := cas.ReadLimitContext(ctx, s.launcherRosterPath(account, program), messageLauncherRosterLimit)
	if err != nil {
		return messageLauncherRoster{}, err
	}
	return s.readLauncherRoster(ctx, raw, account, program)
}

func (s *messageStore) verifyMessageStoreOwner(ctx context.Context) error {
	raw, err := cas.ReadLimitContext(ctx, s.ownerPath(), 4096)
	if err != nil {
		return err
	}
	owner, err := readMessageStoreOwner(raw)
	if err != nil {
		return err
	}
	if owner.Nonce != s.ownerNonce {
		return errors.New("messages: store owner changed")
	}
	return nil
}

// The native binding owner supplies box only after proving the helper launch.
// An unboxed binding can use ordinary addresses, including old ones, but a
// known boxed key never leaves its original custody.
func (s *messageStore) checkLauncherBinding(ctx context.Context, account, program, name, box string) error {
	program = s.launcherProgram(account, program)
	if account == "" || program == "" || !validLauncherContext(name) || box != "" && !identity.ValidOneBoxSubject(box) {
		return errMessageRosterConflict
	}
	roster, err := s.launcherRoster(ctx, account, program)
	if err != nil {
		return err
	}
	if row, live := roster.Chats[name]; live {
		if row.Box == box {
			return nil
		}
		return errMessageRosterConflict
	}
	if _, retired := roster.Retired[name]; retired || box != "" {
		return errMessageChatRetired
	}
	return nil
}

// launcherChatName resolves one vendor ID through the roster's sole active
// occurrence. A retired replacement preserves custody of the original ID.
func (r messageLauncherRoster) launcherChatName(original string) string {
	replacement := nativecli.LegacyChatReplacement(original)
	if _, live := r.Chats[replacement]; live {
		return replacement
	}
	if _, retired := r.Retired[replacement]; retired {
		return replacement
	}
	return original
}

func (s *messageStore) checkLauncherVendorBinding(ctx context.Context, account, program, vendorChat, box string) error {
	program = s.launcherProgram(account, program)
	roster, err := s.launcherRoster(ctx, account, program)
	if err != nil {
		return err
	}
	name := roster.launcherChatName(s.chatContextName(account, program, vendorChat))
	row, live := roster.Chats[name]
	if !live {
		return errMessageChatRetired
	}
	if row.VendorChat != vendorChat || row.Box != box {
		return errMessageRosterConflict
	}
	return nil
}

// A boxed native binding keeps its observed claim only in memory. The
// verified launcher roster is the sole durable owner of the boxed chat.
func (s *messageStore) contextForAdmittedChatScope(ctx context.Context, account, program, chat, box, enrollment string, claims ...*msg.ChatBinding) (string, error) {
	program = s.launcherProgram(account, program)
	if account == "" || program == "" || !validLauncherChatID(chat) || !identity.ValidOneBoxSubject(box) ||
		len(claims) != 1 || claims[0] == nil || claims[0].ChatID != chat || claims[0].Launch != nil {
		return "", errMessageRosterConflict
	}
	name := s.chatContextName(account, program, chat)
	claim := claims[0]
	err := s.changeOwner(ctx, func(owner *messageStoreOwner) error {
		roster, err := s.launcherRoster(ctx, account, program)
		if err != nil {
			return err
		}
		name = roster.launcherChatName(name)
		row, live := roster.Chats[name]
		if !live {
			return errMessageChatRetired
		}
		if row.Box != box || row.VendorChat != chat {
			return errMessageRosterConflict
		}
		key := s.chatKey(account, program, chat)
		if _, replacement := roster.replacements[name]; replacement {
			if err := roster.checkReplacementEnrollment(name, enrollment); err != nil {
				return err
			}
		} else {
			if err := s.keepChatEnrollment(ctx, owner.Nonce, key, name, box, enrollment, false); err != nil {
				return err
			}
		}
		kept := messageChatBindingRecord{Profile: "messages-chat@1", Owner: s.ownerNonce, Context: name,
			Account: account, Program: program, Chat: chat, Title: nativeMessageHeader(claim.ChatTitle),
			LauncherBox: box, LastSeenUnixMs: row.Seen}
		s.rememberChat(key, kept, enrollment, s.now().UnixMilli(), s.chatWrites.Add(1))
		return nil
	})
	if err != nil {
		return "", err
	}
	return name, nil
}

func (s *messageStore) checkpointLauncherChatSeen(ctx context.Context, key string, expected messageChatBindingRecord, seen int64, generation uint64) error {
	return s.changeOwner(ctx, func(_ *messageStoreOwner) error {
		s.chatsMu.Lock()
		memo := s.chats[key]
		current := memo != nil && memo.write == generation
		s.chatsMu.Unlock()
		if !current {
			return nil
		}
		var durable int64
		err := cas.ChangeLimitContext(ctx, s.launcherRosterPath(expected.Account, expected.Program), messageLauncherRosterLimit, func(raw []byte) ([]byte, error) {
			roster, err := s.readLauncherRoster(ctx, raw, expected.Account, expected.Program)
			if err != nil {
				return nil, err
			}
			row, live := roster.Chats[expected.Context]
			if !live || row.Box != expected.LauncherBox || row.VendorChat != expected.Chat {
				return raw, nil
			}
			durable = max(row.Seen, seen)
			if row.Seen == durable {
				return raw, nil
			}
			row.Seen = durable
			roster.Chats[expected.Context] = row
			return s.writeLauncherRoster(ctx, roster)
		})
		if err != nil || durable == 0 {
			return err
		}
		s.chatsMu.Lock()
		memo.durable, memo.kept.LastSeenUnixMs = durable, durable
		s.chatsMu.Unlock()
		return nil
	})
}

func (s *messageStore) checkOrdinaryChatConflict(ctx context.Context, account, program, chat string) error {
	// An old association may omit native facts. Its exact binding path
	// still proves it already owns that vendor key in the ordinary store.
	key := s.chatKey(account, program, chat)
	ordinary, err := cas.ReadLimitContext(ctx, s.chatBindingPath(key), messageChatBindingLimit)
	if err != nil {
		return err
	}
	if ordinary != nil {
		return errMessageRosterConflict
	}
	return nil
}

func (r *messageLauncherRoster) countBoxChats(box string) int64 {
	var count int64
	for _, row := range r.Chats {
		if row.Box == box {
			count++
		}
	}
	return count
}

// ensureLauncherChatForOpen is the single-chat add on the already proved
// boxed Open path. A repeated Open keeps the row, including any title later
// published by its launcher. Only a roster report may restore a retired row.
func (s *messageStore) ensureLauncherChatForOpen(ctx context.Context, account, program, box, vendorChat string) (string, error) {
	return s.ensureAdmittedLauncherChatForOpen(ctx, account, program, box, vendorChat, messageChatAdmission{})
}

func (s *messageStore) ensureAdmittedLauncherChatForOpen(ctx context.Context, account, program, box, vendorChat string, admission messageChatAdmission) (string, error) {
	program = s.launcherProgram(account, program)
	enrollment := admission.Identity
	if account == "" || program == "" || !identity.ValidOneBoxSubject(box) || !validLauncherChatID(vendorChat) {
		return "", errMessageRosterConflict
	}
	name := s.chatContextName(account, program, vendorChat)
	original := name
	err := s.changeOwner(ctx, func(owner *messageStoreOwner) error {
		return cas.ChangeLimitContext(ctx, s.launcherRosterPath(account, program), messageLauncherRosterLimit, func(raw []byte) ([]byte, error) {
			roster, err := s.readLauncherRoster(ctx, raw, account, program)
			if err != nil {
				return nil, err
			}
			name = roster.launcherChatName(original)
			if row, live := roster.Chats[name]; live {
				if row.Box != box || row.VendorChat != vendorChat {
					return nil, errMessageRosterConflict
				}
				if _, replacement := roster.replacements[name]; replacement {
					if err := roster.checkReplacementEnrollment(name, enrollment); err != nil {
						return nil, err
					}
					if roster.sealReplacements {
						return s.writeLauncherRoster(ctx, roster)
					}
					return raw, nil
				}
				err := s.keepChatEnrollment(ctx, owner.Nonce, s.chatKey(account, program, vendorChat), name, box, enrollment, false)
				if err == nil {
					return raw, nil
				}
				if name != original || !errors.Is(err, errMessageChatEnrollmentMissing) {
					return nil, err
				}
				// A legacy row bound under the current Keep rejoins its inbox.
				if legacyLauncherChatReadmitted(admission) {
					if err := s.keepChatEnrollment(ctx, owner.Nonce, s.chatKey(account, program, vendorChat), name, box, enrollment, true); err != nil {
						return nil, err
					}
					log.Printf("messages: legacy boxed %s chat re-admitted under the current Keep (kept %s)", program,
						time.UnixMilli(admission.KeptMs).UTC().Format(time.RFC3339))
					return raw, nil
				}
				name = nativecli.LegacyChatReplacement(original)
				if roster.replacements == nil {
					roster.replacements = map[string]launcherReplacement{}
				}
				delete(roster.Chats, original)
				roster.Retired[original] = messageRetiredLauncherChat{Box: box}
				row.Seen = s.now().UnixMilli()
				roster.Chats[name] = row
				roster.replacements[name] = launcherReplacement{Enrollment: enrollment, Chat: row}
				return s.writeLauncherRoster(ctx, roster)
			}
			if row, retired := roster.Retired[name]; retired {
				if row.Box != box {
					return nil, errMessageRosterConflict
				}
				return nil, errMessageChatRetired
			}
			if err := s.checkOrdinaryChatConflict(ctx, account, program, vendorChat); err != nil {
				return nil, err
			}
			if roster.countBoxChats(box) >= messageLauncherChatLimit {
				return nil, errMessageRosterFull
			}
			if err := s.keepChatEnrollment(ctx, owner.Nonce, s.chatKey(account, program, vendorChat), name, box, enrollment, true); err != nil {
				return nil, err
			}
			roster.Chats[name] = messageLauncherChat{VendorChat: vendorChat, Box: box, Seen: s.now().UnixMilli()}
			return s.writeLauncherRoster(ctx, roster)
		})
	})
	if err != nil {
		return "", err
	}
	return name, nil
}

// Only the runtime component holding the launcher's verified box and exact
// kept helper may call this. Complete refers to that box alone. Hold the
// durable owner across collision checks and publication, as native chat
// binding acquires the same lock before writing its chat association.
func (s *messageStore) reconcileLauncherRoster(ctx context.Context, account, program, box string, chats []messageRetainedChat, complete bool) (int64, int64, error) {
	return s.reconcileAdmittedLauncherRoster(ctx, account, program, box, "", chats, complete)
}

func (s *messageStore) reconcileAdmittedLauncherRoster(ctx context.Context, account, program, box, enrollment string, chats []messageRetainedChat, complete bool) (int64, int64, error) {
	program = s.launcherProgram(account, program)
	if account == "" || program == "" || !identity.ValidOneBoxSubject(box) {
		return 0, 0, errMessageRosterConflict
	}
	if len(chats) > messageLauncherChatLimit {
		return 0, 0, errMessageRosterFull
	}
	incoming := make(map[string]messageLauncherChat, len(chats))
	seen := s.now().UnixMilli()
	for _, chat := range chats {
		if !validLauncherChatID(chat.VendorChat) || len(chat.Title) > 256 || !utf8.ValidString(chat.Title) {
			return 0, 0, errMessageRosterConflict
		}
		name := s.chatContextName(account, program, chat.VendorChat)
		if _, duplicate := incoming[name]; duplicate {
			return 0, 0, errMessageRosterConflict
		}
		incoming[name] = messageLauncherChat{VendorChat: chat.VendorChat, Title: nativeMessageHeader(chat.Title), Box: box, Seen: seen}
	}
	var retained, retired int64
	err := s.changeOwner(ctx, func(owner *messageStoreOwner) error {
		var retiredChats []messageLauncherChat
		err := cas.ChangeLimitContext(ctx, s.launcherRosterPath(account, program), messageLauncherRosterLimit, func(raw []byte) ([]byte, error) {
			roster, err := s.readLauncherRoster(ctx, raw, account, program)
			if err != nil {
				return nil, err
			}
			var newRows []string
			active := make(map[string]messageLauncherChat, len(incoming))
			for original, chat := range incoming {
				name := roster.launcherChatName(original)
				active[name] = chat
				row, live := roster.Chats[name]
				if live && row.Box != box {
					return nil, errMessageRosterConflict
				}
				if row, retired := roster.Retired[name]; retired {
					if row.Box != box {
						return nil, errMessageRosterConflict
					}
					if row.Pending {
						return nil, errMessageRosterPending
					}
				} else if !live {
					newRows = append(newRows, name)
				}
				if err := s.checkOrdinaryChatConflict(ctx, account, program, chat.VendorChat); err != nil {
					return nil, err
				}
			}
			if complete {
				for name, row := range roster.Chats {
					if _, kept := active[name]; !kept && row.Box == box {
						roster.Retired[name] = messageRetiredLauncherChat{Box: box, Pending: true}
						delete(roster.Chats, name)
						retiredChats = append(retiredChats, row)
					}
				}
			}
			for name, chat := range active {
				delete(roster.Retired, name)
				chat.Seen = max(chat.Seen, roster.Chats[name].Seen)
				roster.Chats[name] = chat
			}
			retained = roster.countBoxChats(box)
			if retained > messageLauncherChatLimit {
				return nil, errMessageRosterFull
			}
			for _, name := range newRows {
				recordKey := s.chatOccurrenceKey(account, program, active[name].VendorChat, name)
				if err := s.keepChatEnrollment(ctx, owner.Nonce, recordKey, name, box, enrollment, true); err != nil {
					return nil, err
				}
			}
			return s.writeLauncherRoster(ctx, roster)
		})
		if err != nil {
			return err
		}
		retired = int64(len(retiredChats))
		if retired != 0 {
			s.chatsMu.Lock()
			for _, row := range retiredChats {
				key := s.chatKey(account, program, row.VendorChat)
				if memo := s.chats[key]; memo != nil && memo.kept.LauncherBox == box {
					delete(s.chats, key)
				}
			}
			s.chatsMu.Unlock()
		}
		return nil
	})
	if err != nil {
		return 0, 0, err
	}
	return retained, retired, nil
}

// Retiring removes a row's authority before taking its queue lock. A new
// acceptance checks that durable mark while it holds the same lock used to
// publish the acceptance. If it already passed, draining sees its record.
func (s *messageStore) launcherDeliveryTarget(ctx context.Context, account, program, name string) (messageLauncherChat, error) {
	program = s.launcherProgram(account, program)
	roster, err := s.launcherRoster(ctx, account, program)
	if err != nil {
		return messageLauncherChat{}, err
	}
	if _, retired := roster.Retired[name]; retired {
		return messageLauncherChat{}, errMessageChatRetired
	}
	return roster.Chats[name], nil
}

// A first-use request with no affirmative permit cannot learn the archive
// state from either the admission read or the queue publication fence.
func retiredLauncherSendResult(held bool) msg.SendResult {
	// A sender still awaiting permission hears what an unknown chat answers.
	out := msg.SendResult{Outcome: msg.OutcomeUnavailable, Reason: "session_unknown"}
	if !held {
		out.Reason = string(msg.UndeliveredReasonReceiverGone)
	}
	return out
}

// launcherApp reports whether application's chats are launcher chats, with
// the directory's registered boxes this store was given.
func (s *messageStore) launcherApp(ctx context.Context, application string) bool {
	var registered func(string) bool
	if s != nil && s.registeredBox != nil {
		registered = func(app string) bool { return s.registeredBox(ctx, app) }
	}
	return boxRosterConnector(application, registered)
}

// launcherMarkerPath is the side file that marks the acceptance key, token
// as one for a launcher chat. Older runtimes leave the file alone.
func (s *messageStore) launcherMarkerPath(key, token string) string {
	return filepath.Join(s.dir, "states", key+"-"+token+messageLauncherMarkerSuffix)
}

const messageLauncherMarkerSuffix = "-launcher.json"

func (s *messageStore) markLauncherMessage(ctx context.Context, key, token string) error {
	return cas.ChangeLimitContext(ctx, s.launcherMarkerPath(key, token), messageStateLimit, func([]byte) ([]byte, error) {
		return []byte("{}"), nil
	})
}

// dropLauncherMarker removes the marker of an acceptance that did not commit,
// while no record with its token exists. A removal that fails is left to
// retention.
func (s *messageStore) dropLauncherMarker(ctx context.Context, key, token string) {
	if record, err := s.readRecord(ctx, key); err != nil || record != nil && record.Token == token {
		return
	}
	path := s.launcherMarkerPath(key, token)
	if _, err := removeRecordFile(ctx, path, messageStateLimit, func([]byte) bool { return true }); err != nil {
		log.Printf("messages: the marker of an uncommitted send stays for retention: %v", err)
	}
}

// recordToLauncherChat reports whether record, stored under key, was
// accepted for a launcher chat: by its marker, or for a record stored before
// markers by the catalogue pairing read now. A missing or empty marker is
// absent; one that does not read is an error.
func (s *messageStore) recordToLauncherChat(ctx context.Context, key string, record *messageRecord, request *msg.SendRequest) (bool, error) {
	raw, err := cas.ReadLimitContext(ctx, s.launcherMarkerPath(key, record.Token), messageStateLimit)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	if len(raw) != 0 {
		return true, nil
	}
	receiver, ok := strings.CutPrefix(request.To, "app:")
	return ok && s.launcherApp(ctx, receiver) && validLauncherContext(request.Context), nil
}

func (s *messageStore) requestToLauncherChat(ctx context.Context, request *msg.SendRequest) bool {
	receiver, ok := strings.CutPrefix(request.To, "app:")
	return ok && s.launcherApp(ctx, receiver) && validLauncherContext(request.Context)
}

// A reader or a progress pass may recover this acceptance after the archive
// mark was written and before the launcher has retried the queue drain.
func (s *messageStore) finishRetiringMessage(ctx context.Context, key string, record *messageRecord, request *msg.SendRequest) (*messageRecord, error) {
	launcher, err := s.recordToLauncherChat(ctx, key, record, request)
	if err != nil {
		return nil, err
	}
	if !launcher || record.Alias || record.Control || record.Forward != nil ||
		record.Acked || record.ExpiresUnixMs <= s.now().UnixMilli() {
		return nil, nil
	}
	roster, err := s.launcherRoster(ctx, record.Actor.Account, s.launcherProgram(record.Actor.Account, record.Receiver))
	if err != nil {
		return nil, err
	}
	if _, retired := roster.Retired[request.Context]; !retired {
		return nil, nil
	}
	if record.Delivery != nil {
		return record, nil
	}
	if err := s.finishDelivery(ctx, key, record.Token, msg.DeliveryUndelivered, msg.UndeliveredReasonReceiverGone); err != nil {
		return nil, err
	}
	current, err := s.readRecord(ctx, key)
	if err != nil {
		return nil, err
	}
	if current == nil || current.Token != record.Token || current.Delivery == nil {
		return nil, errors.New("messages: retired acceptance changed")
	}
	return current, nil
}

// Settlement can be retried after an interrupted drain. Keep the roster
// lock until the queue is cleared and the pending mark is removed, so the
// publisher cannot restore a row while its earlier queue is being retired.
func (s *messageStore) settleLauncherRetirements(ctx context.Context, account, program, box string) error {
	program = s.launcherProgram(account, program)
	if account == "" || program == "" || !identity.ValidOneBoxSubject(box) {
		return errMessageRosterConflict
	}
	if err := s.verifyMessageStoreOwner(ctx); err != nil {
		return err
	}
	return cas.ChangeLimitContext(ctx, s.launcherRosterPath(account, program), messageLauncherRosterLimit, func(raw []byte) ([]byte, error) {
		if raw == nil {
			return nil, nil
		}
		roster, err := s.readLauncherRoster(ctx, raw, account, program)
		if err != nil {
			return nil, err
		}
		names := []string{}
		for name, row := range roster.Retired {
			if row.Box == box && row.Pending {
				names = append(names, name)
			}
		}
		if len(names) == 0 {
			return raw, nil
		}
		sort.Strings(names)
		for _, name := range names {
			if err := s.retireLauncherQueue(ctx, account, program, name); err != nil {
				return nil, err
			}
			roster.Retired[name] = messageRetiredLauncherChat{Box: box}
		}
		return s.writeLauncherRoster(ctx, roster)
	})
}

func (s *messageStore) retireLauncherQueue(ctx context.Context, account, program, name string) error {
	return s.retireChatQueue(ctx, account, program, name, msg.UndeliveredReasonReceiverGone, func(key string, record *messageRecord, request *msg.SendRequest) (bool, error) {
		return s.recordToLauncherChat(ctx, key, record, request)
	})
}

// retireChatQueue ends every unexpired message waiting in a retired chat's
// inbox as undelivered with reason, reported to its sender, and empties the
// queue. addressed confirms each record still names this kind of inbox.
func (s *messageStore) retireChatQueue(ctx context.Context, account, program, name string, reason msg.UndeliveredReason, addressed func(string, *messageRecord, *msg.SendRequest) (bool, error)) error {
	programs, err := s.inboxPrograms(ctx, account, program, name)
	if err != nil {
		return err
	}
	for _, p := range programs {
		s.noteChatRetired(account, p, name)
		for _, path := range []string{s.queuePath(account, p, name), s.heldQueuePath(account, p, name)} {
			if err := s.retireQueueFile(ctx, path, account, p, name, reason, addressed); err != nil {
				return err
			}
		}
	}
	return nil
}

// noteChatRetired tells the rights owner which sender chat retired. A
// full-tools rule names the sender chat by its inbox, the context its thread
// records (actor.returnContext): name itself.
func (s *messageStore) noteChatRetired(account, program, name string) {
	sender, ok := strings.CutPrefix(program, "app:")
	if s.chatRetired == nil || !ok {
		return
	}
	s.chatRetired(account, sender, name)
}

func (s *messageStore) retireQueueFile(ctx context.Context, path, account, program, name string, reason msg.UndeliveredReason, addressed func(string, *messageRecord, *msg.SendRequest) (bool, error)) error {
	return cas.ChangeLimitContext(ctx, path, 64<<10, func(raw []byte) ([]byte, error) {
		q, err := readMessageQueue(raw)
		if err != nil || raw == nil {
			return raw, err
		}
		for _, ref := range q.Pointers {
			record, err := s.recordForPointer(ctx, ref)
			if err != nil {
				return nil, err
			}
			if record == nil || record.Token != ref.Token {
				if ref.Pending || ref.ExpiresUnixMs <= s.now().UnixMilli() {
					if _, running := s.accepting.Load(ref.Token); ref.Pending && running {
						// The send is still being accepted: it answers that
						// the chat is gone and leaves nothing here.
						s.retiredAccepting.Store(ref.Token, struct{}{})
					}
					continue
				}
				return nil, errors.New("messages: retired inbox lost canonical acceptance")
			}
			if record.ExpiresUnixMs <= s.now().UnixMilli() {
				continue
			}
			request, err := decodeRetainedMessageRequest(record.Spec)
			if err != nil {
				return nil, err
			}
			same, err := addressed(ref.Key, record, request)
			if err != nil {
				return nil, err
			}
			if record.Actor.Account != account || record.Receiver != program || !same || request.Context != name {
				return nil, errors.New("messages: retired inbox acceptance changed")
			}
			if err := s.finishDelivery(ctx, ref.Key, ref.Token, msg.DeliveryUndelivered, reason); err != nil {
				return nil, err
			}
		}
		q.Pointers = q.Pointers[:0]
		return json.Marshal(q)
	})
}
