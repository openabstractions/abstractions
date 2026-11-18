package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"time"

	cas "github.com/openabstractions/abstraction-cas/go"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/nativecli"
)

// The nonce and required wake counter share one atomic owner record. Expiring
// individual messages never replaces it. A reset creates a different owner.
type messageStoreOwner struct {
	Profile string
	Nonce   string
	Next    *uint64
	Pending *messageWakeReservation `json:",omitempty"`
}

func readMessageStoreOwner(raw []byte) (messageStoreOwner, error) {
	var owner messageStoreOwner
	if raw == nil {
		return owner, errors.New("messages: durable store owner missing")
	}
	if err := messageStoredJSON(raw, &owner); err != nil {
		return owner, err
	}
	if owner.Profile != "messages-owner@1" || !oasetup.AgentHex(owner.Nonce, 24) || owner.Next == nil {
		return owner, errors.New("messages: durable owner/counter corrupted")
	}
	return owner, nil
}

func (s *messageStore) ownerPath() string { return filepath.Join(s.dir, "sequences", "owner.json") }

func (s *messageStore) initializeOwner() error {
	token, err := applicationToken()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return cas.ChangeLimitContext(ctx, s.ownerPath(), 4096, func(raw []byte) ([]byte, error) {
		if raw == nil {
			raw, err = json.Marshal(messageStoreOwner{Profile: "messages-owner@1", Nonce: token, Next: new(uint64)})
			if err != nil {
				return nil, err
			}
		}
		owner, err := readMessageStoreOwner(raw)
		if err != nil {
			return nil, err
		}
		s.ownerNonce = owner.Nonce
		return raw, nil
	})
}

func (s *messageStore) changeOwner(ctx context.Context, edit func(*messageStoreOwner) error) error {
	return cas.ChangeLimitContext(ctx, s.ownerPath(), 4096, func(raw []byte) ([]byte, error) {
		owner, err := readMessageStoreOwner(raw)
		if err != nil {
			return nil, err
		}
		if owner.Nonce != s.ownerNonce {
			return nil, errors.New("messages: store owner changed")
		}
		if err := edit(&owner); err != nil {
			return nil, err
		}
		return json.Marshal(owner)
	})
}

type messageChatBindingRecord struct {
	Profile, Owner, Context       string
	Account, Program, Chat, Title string          `json:",omitempty"`
	Launch                        *msg.ChatLaunch `json:",omitempty"`
	CwdKey                        string          `json:",omitempty"`
	LauncherBox                   string          `json:",omitempty"`
	LastSeenUnixMs                int64           `json:"LastSeen,omitempty"`
	Archived                      bool            `json:"-"`
}

const messageChatBindingLimit = 32 << 10

func messageChatLaunchKey(chat string, launch *msg.ChatLaunch) (string, error) {
	if launch == nil {
		return "", nil
	}
	if launch.Session != chat || len(launch.Session) > 128 || !filepath.IsAbs(launch.Cwd) || len(launch.Cwd) > 4096 || identity.LocalPath(launch.Cwd) != nil {
		return "", errors.New("messages: incomplete host launch correlation")
	}
	switch launch.Origin {
	case msg.ChatOriginDesktop, msg.ChatOriginCli:
	default:
		return "", errors.New("messages: unknown host origin")
	}
	switch launch.Mode {
	case msg.ChatModePlan, msg.ChatModeReadOnly, msg.ChatModeDefault, msg.ChatModeAcceptEdits:
	default:
		return "", errors.New("messages: unknown host mode")
	}
	info, err := os.Stat(launch.Cwd)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", errors.New("messages: host cwd is not a directory")
	}
	return identity.FileKey(launch.Cwd)
}

// chatContextName is the one chat-* name of a conversation: the bind path
// and discovery both name a conversation by it (architect ruling 1, AB-1s).
func (s *messageStore) chatContextName(account, program, chat string) string {
	return "chat-" + messageDigest(s.ownerNonce + "\x00" + account + "\x00" + program + "\x00" + chat)[:48]
}

// messageChatMemo is the durable chat binding record as this store last
// wrote it, and the runtime's latest observation of the chat.
// LastSeenUnixMs is observation time: a renewal keeps it here, and the record
// holds it as of the last binding change or checkpoint.
type messageChatMemo struct {
	kept    messageChatBindingRecord
	seen    int64
	durable int64
	// enrollment is the private receipt validated under the store owner.
	enrollment string
	// write is the order of kept's write among this store's chat record
	// writes, taken under the record's file lock. Two first claims of one
	// chat can finish in either order; the memo keeps the later write, which
	// is the record on disk.
	write uint64
}

// messageChatWritten runs after a chat binding write and before the memo
// records it. Tests use it to order two writers; it is nil otherwise.
var messageChatWritten func(messageChatBindingRecord)

// messageChatSeenCheckpoint is how stale a record's last-seen time may grow
// while the chat stays bound. It bounds what a runtime restart loses of a
// retained chat's "last seen" display.
var messageChatSeenCheckpoint = 10 * time.Minute

func (s *messageStore) chatKey(account, program, chat string) string {
	return messageDigest(account + "\x00" + program + "\x00" + chat)
}

func (s *messageStore) chatBindingPath(key string) string {
	if strings.HasPrefix(key, "replacement-") {
		return filepath.Join(s.dir, "sequences", key+".json")
	}
	return filepath.Join(s.dir, "sequences", "chat-"+key+".json")
}

func (s *messageStore) chatRecordKey(row messageChatBindingRecord) string {
	return s.chatOccurrenceKey(row.Account, row.Program, row.Chat, row.Context)
}

func (s *messageStore) chatOccurrenceKey(account, program, chat, canonical string) string {
	key := s.chatKey(account, program, chat)
	if canonical == nativecli.LegacyChatReplacement(s.chatContextName(account, program, chat)) {
		return "replacement-" + key
	}
	return key
}

// sameChatClaim reports a claim that leaves kept's binding facts unchanged:
// account, program, chat, title and launch facts. An empty title matches. The launch's file key stays
// kept's while its launch facts are unchanged.
func sameChatClaim(kept messageChatBindingRecord, account, program, chat string, claim *msg.ChatBinding) bool {
	if kept.Account != account || kept.Program != program || kept.Chat != chat || claim.ChatTitle != "" && kept.Title != nativeMessageHeader(claim.ChatTitle) {
		return false
	}
	if claim.Launch == nil || kept.Launch == nil {
		return claim.Launch == nil && kept.Launch == nil && kept.CwdKey == ""
	}
	return *claim.Launch == *kept.Launch && kept.CwdKey != ""
}

// contextForChat returns the chat's canonical context. A claim whose binding
// facts match the record this store wrote changes only the in-memory last
// seen time and performs no file I/O: it runs under the application
// directory lock on every chat renewal. A changed or first claim rewrites the
// record durably.
func (s *messageStore) contextForChat(ctx context.Context, account, program, chat string, claims ...*msg.ChatBinding) (string, error) {
	return s.contextForAdmittedChat(ctx, account, program, chat, messageChatAdmission{}, claims...)
}

func (s *messageStore) contextForAdmittedChat(ctx context.Context, account, program, chat string, admission messageChatAdmission, claims ...*msg.ChatBinding) (string, error) {
	canonical, finish, err := s.bindAdmittedChat(ctx, account, program, chat, admission, claims...)
	if err == nil {
		finish()
	}
	return canonical, err
}

// bindAdmittedChat writes the chat binding and returns finish, which retires
// the address the chat left and then remembers the claim. A caller holding
// another lock runs finish after releasing it. A claim is remembered only
// after its retirement succeeded, so a failed pass repeats on the next claim.
func (s *messageStore) bindAdmittedChat(ctx context.Context, account, program, chat string, admission messageChatAdmission, claims ...*msg.ChatBinding) (string, func(), error) {
	enrollment := admission.Identity
	if account == "" || program == "" || chat == "" {
		return "", nil, errors.New("messages: chat binding missing")
	}
	key := s.chatKey(account, program, chat)
	recordKey := key
	canonical := s.chatContextName(account, program, chat)
	var claim *msg.ChatBinding
	if len(claims) != 0 {
		claim = claims[0]
	}
	now := s.now().UnixMilli()
	if kept, ok := s.rememberChatContext(account, program, chat, "", enrollment, claim); ok {
		return kept, func() {}, nil
	}
	var cwdKey string
	if claim != nil {
		if claim.ChatID != chat {
			return "", nil, errors.New("messages: host chat correlation changed")
		}
		var err error
		cwdKey, err = messageChatLaunchKey(chat, claim.Launch)
		if err != nil {
			return "", nil, err
		}
	}
	var stored messageChatBindingRecord
	var write uint64
	// first is the earliest time this store knows for the chat: now for a
	// new chat, its record's last-seen time for a chat bound before start
	// records existed. It seeds a missing start record.
	var first int64
	if s.chatWrite != nil {
		s.chatWrite()
	}
	// continued is the predecessor's chat key when this binding continues it.
	var continued string
	err := s.changeOwner(ctx, func(owner *messageStoreOwner) error {
		// readmit lets the current Keep write the first receipt for a legacy
		// row it proved it may own.
		readmit := false
		writeBinding := func() error {
			return cas.ChangeLimitContext(ctx, s.chatBindingPath(recordKey), messageChatBindingLimit, func(raw []byte) ([]byte, error) {
				kept := messageChatBindingRecord{Profile: "messages-chat@1", Owner: owner.Nonce, Context: canonical}
				first = now
				if raw != nil {
					if err := messageStoredJSON(raw, &kept); err != nil {
						return nil, err
					}
					if kept.Profile != "messages-chat@1" || kept.Owner != owner.Nonce ||
						!applicationContextName.MatchString(kept.Context) || kept.LauncherBox != "" {
						return nil, errors.New("messages: retained chat binding changed")
					}
					if recordKey != key && kept.Context != canonical {
						return nil, errors.New("messages: replacement chat binding changed")
					}
					if kept.Account != "" && (kept.Account != account || kept.Program != program || kept.Chat != chat) {
						return nil, errors.New("messages: retained host correlation changed")
					}
					canonical = kept.Context
					if kept.LastSeenUnixMs > 0 {
						first = min(kept.LastSeenUnixMs, now)
					}
				}
				if claim == nil && raw != nil {
					return raw, nil
				}
				if claim != nil {
					if err := s.keepChatEnrollment(ctx, owner.Nonce, recordKey, canonical, "", enrollment, raw == nil || readmit); err != nil {
						return nil, err
					}
					kept.Account, kept.Program, kept.Chat = account, program, chat
					// An empty title is unknown and keeps the recorded one.
					if claim.ChatTitle != "" {
						kept.Title = nativeMessageHeader(claim.ChatTitle)
					}
					kept.LastSeenUnixMs = now
					kept.Launch, kept.CwdKey = nil, ""
					if claim.Launch != nil {
						copy := *claim.Launch
						kept.Launch, kept.CwdKey = &copy, cwdKey
					}
				}
				stored, write = kept, s.chatWrites.Add(1)
				return json.Marshal(kept)
			})
		}
		if err := s.checkLauncherBinding(ctx, account, program, canonical, ""); err != nil {
			return err
		}
		writeReplacement := func() error {
			canonical = nativecli.LegacyChatReplacement(canonical)
			recordKey = "replacement-" + key
			if err := s.checkLauncherBinding(ctx, account, program, canonical, ""); err != nil {
				return err
			}
			// A chat whose single replacement was also continued has moved on.
			if claim != nil {
				if succeeded, err := s.chatSucceeded(ctx, recordKey); err != nil || succeeded {
					if err == nil {
						err = errMessageChatSucceeded
					}
					return err
				}
			}
			return writeBinding()
		}
		if claim != nil && enrollment != "" {
			raw, err := cas.ReadLimitContext(ctx, s.chatBindingPath("replacement-"+key), messageChatBindingLimit)
			if err != nil {
				return err
			}
			if raw != nil {
				return writeReplacement()
			}
		}
		if claim != nil {
			// A later chat continued this one and holds its address.
			succeeded, err := s.chatSucceeded(ctx, key)
			if err != nil {
				return err
			}
			if succeeded {
				return writeReplacement()
			}
			if admission.Predecessor != "" {
				inherited, predecessor, err := s.continuePredecessor(ctx, owner.Nonce, account, program, chat, admission.Predecessor, enrollment)
				if err != nil {
					return err
				}
				if inherited != "" {
					canonical, continued = inherited, predecessor
				}
			}
		}
		err := writeBinding()
		// A legacy row's inbox is its own name, or the stored inbox of a row
		// carried from the app's former program; a replacement or a
		// continued chat stays history.
		if !errors.Is(err, errMessageChatEnrollmentMissing) || !oasetup.AgentHex(enrollment, 24) || recordKey != key || continued != "" ||
			canonical == nativecli.LegacyChatReplacement(s.chatContextName(account, program, chat)) {
			return err
		}
		// A legacy row bound after the current Keep is re-admitted with its
		// inbox. An older one remains history: this chat's single replacement
		// carries a new receipt and can never be replaced again.
		ok, started, err := s.legacyChatReadmitted(ctx, key, admission)
		if err != nil {
			return err
		}
		if !ok {
			return writeReplacement()
		}
		readmit = true
		if err := writeBinding(); err != nil {
			return err
		}
		log.Printf("messages: legacy %s chat re-admitted under the current Keep (chat bound %s, kept %s)", program,
			time.UnixMilli(started).UTC().Format(time.RFC3339), time.UnixMilli(admission.KeptMs).UTC().Format(time.RFC3339))
		return nil
	})
	s.forgetRetained()
	if err != nil {
		return "", nil, err
	}
	if continued != "" {
		// The predecessor's next claim reads its record again and moves to
		// its fresh address.
		s.chatsMu.Lock()
		delete(s.chats, continued)
		s.chatsMu.Unlock()
		log.Printf("messages: %s chat continues its predecessor's inbox (host session record)", program)
	}
	if claim != nil {
		if messageChatWritten != nil {
			messageChatWritten(stored)
		}
		s.recordChatStarted(ctx, recordKey, canonical, first)
	}
	finish := func() {
		if recordKey != key {
			// The chat moved to its single replacement. Unless a later chat
			// continued it and holds its address, the original address is
			// history: every message still waiting there ends context_closed.
			original := s.chatContextName(account, program, chat)
			succeeded, err := s.chatSucceeded(ctx, key)
			if err == nil && !succeeded {
				err = s.retireChatQueue(ctx, account, program, original, msg.UndeliveredReasonContextClosed, s.messageCanonicalChatRequest(ctx))
			}
			if err != nil {
				log.Printf("messages: retired %s chat keeps waiting messages until the next claim: %v", program, err)
				return
			}
		}
		if claim != nil {
			s.rememberChat(key, stored, enrollment, now, write)
		}
	}
	return canonical, finish, nil
}

// rememberedChatContext answers a claim whose binding facts match the record
// this store wrote, recording the observation in memory. It performs no file
// I/O.
func (s *messageStore) rememberedChatContext(account, program, chat string, claim *msg.ChatBinding) (string, bool) {
	return s.rememberChatContext(account, program, chat, "", "", claim)
}

func (s *messageStore) rememberChatContext(account, program, chat, box, enrollment string, claim *msg.ChatBinding) (string, bool) {
	if claim == nil || claim.ChatID != chat {
		return "", false
	}
	now := s.now().UnixMilli()
	s.chatsMu.Lock()
	defer s.chatsMu.Unlock()
	if memo := s.chats[s.chatKey(account, program, chat)]; memo != nil && memo.kept.LauncherBox == box && memo.enrollment == enrollment && sameChatClaim(memo.kept, account, program, chat, claim) {
		memo.seen = max(memo.seen, now)
		return memo.kept.Context, true
	}
	return "", false
}

// keptChatTitle is the title this store keeps for the chat, empty when it
// keeps none in memory.
func (s *messageStore) keptChatTitle(account, program, chat string) string {
	s.chatsMu.Lock()
	defer s.chatsMu.Unlock()
	if memo := s.chats[s.chatKey(account, program, chat)]; memo != nil && memo.kept.Account == account && memo.kept.Chat == chat {
		return memo.kept.Title
	}
	return ""
}

// rememberChat records the binding record written as write, observed at
// seen. A memo of a later write stays: that write is the record on disk.
func (s *messageStore) rememberChat(key string, kept messageChatBindingRecord, enrollment string, seen int64, write uint64) {
	if kept.Launch != nil {
		copy := *kept.Launch
		kept.Launch = &copy
	}
	s.chatsMu.Lock()
	defer s.chatsMu.Unlock()
	if s.chats == nil {
		s.chats = map[string]*messageChatMemo{}
	}
	memo := s.chats[key]
	if memo == nil {
		memo = &messageChatMemo{}
		s.chats[key] = memo
	}
	memo.seen = max(memo.seen, seen)
	if write < memo.write {
		return
	}
	memo.kept, memo.enrollment, memo.durable, memo.write = kept, enrollment, kept.LastSeenUnixMs, write
}

// messageChatStartRecord is when OA first bound a chat. It lives in its own
// folder beside the chat binding records, which an earlier runtime reads
// unchanged. Listings name chats that share a title by this time, so a chat
// keeps its listed name when its host reconnects or the runtime restarts.
type messageChatStartRecord struct {
	Profile       string
	StartedUnixMs int64 `json:"Started"`
}

const messageChatStartProfile = "messages-chat-start@1"

func (s *messageStore) chatStartPath(key string) string {
	return filepath.Join(s.dir, "starts", "chat-"+key+".json")
}

// errMessageChatStartDamaged marks a start record that exists and cannot be
// used: oversized, malformed or of another profile.
var errMessageChatStartDamaged = errors.New("messages: chat start record damaged")

const messageChatStartLimit = 4096

// readChatStart returns the chat's start record time, or 0 when it has none.
func (s *messageStore) readChatStart(ctx context.Context, key string) (int64, error) {
	raw, err := cas.ReadLimitContext(ctx, s.chatStartPath(key), messageChatStartLimit)
	if errors.Is(err, cas.ErrTooLarge) {
		return 0, fmt.Errorf("%w: %v", errMessageChatStartDamaged, err)
	}
	if err != nil || raw == nil {
		return 0, err
	}
	var kept messageChatStartRecord
	if err := messageStoredJSON(raw, &kept); err != nil {
		return 0, fmt.Errorf("%w: %v", errMessageChatStartDamaged, err)
	}
	if kept.Profile != messageChatStartProfile || kept.StartedUnixMs <= 0 {
		return 0, errMessageChatStartDamaged
	}
	return kept.StartedUnixMs, nil
}

// replaceChatStart writes started over a damaged start record without
// reading it, so a record of any size or shape is repaired.
func (s *messageStore) replaceChatStart(key string, started int64) error {
	path := s.chatStartPath(key)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	raw, err := json.Marshal(messageChatStartRecord{Profile: messageChatStartProfile, StartedUnixMs: started})
	if err != nil {
		return err
	}
	return cas.ReplaceLimit(path, messageChatStartLimit, raw)
}

// recordChatStarted keeps the chat's start record, writing first when it has
// none. A chat this runtime already holds a start for does no file I/O. A
// damaged record is replaced with first. A record that cannot be read or
// written now stays on disk, first is used in memory, and one line is logged.
// The write runs outside the store owner check: a superseded runtime can
// still seed a missing record, which is display data and never authority.
func (s *messageStore) recordChatStarted(ctx context.Context, key, contextName string, first int64) {
	if at, ok := s.chatStartedAt(contextName); ok && at.UnixMilli() > 0 {
		return
	}
	started, err := s.readChatStart(ctx, key)
	switch {
	case err == nil && started > 0:
	case err == nil:
		started = first
		path := s.chatStartPath(key)
		if err = os.MkdirAll(filepath.Dir(path), 0700); err == nil {
			err = cas.ChangeLimitContext(ctx, path, messageChatStartLimit, func(raw []byte) ([]byte, error) {
				var kept messageChatStartRecord
				if raw != nil && messageStoredJSON(raw, &kept) == nil && kept.Profile == messageChatStartProfile && kept.StartedUnixMs > 0 {
					started = kept.StartedUnixMs
					return raw, nil
				}
				started = first
				return json.Marshal(messageChatStartRecord{Profile: messageChatStartProfile, StartedUnixMs: first})
			})
		}
	case errors.Is(err, errMessageChatStartDamaged):
		log.Printf("messages: %v; replaced with %s", err, time.UnixMilli(first).Format(time.RFC3339))
		started = first
		err = s.replaceChatStart(key, first)
	default:
		started = first
	}
	if err != nil {
		log.Printf("messages: chat start record not kept (%v); listing uses %s", err, time.UnixMilli(started).Format(time.RFC3339))
	}
	s.rememberChatStart(contextName, started)
}

// rememberChatStart holds started for contextName. 0 records a chat with no
// usable start record, so a listing reads and logs it once; a later bind
// replaces it.
func (s *messageStore) rememberChatStart(contextName string, started int64) {
	s.chatsMu.Lock()
	defer s.chatsMu.Unlock()
	if s.chatStarts == nil {
		s.chatStarts = map[string]int64{}
	}
	if held, ok := s.chatStarts[contextName]; !ok || held <= 0 {
		s.chatStarts[contextName] = started
	}
}

// chatStartedAt is the first-bound time of the chat in contextName, and
// whether this runtime holds one. A held 0 returns the zero time.
func (s *messageStore) chatStartedAt(contextName string) (time.Time, bool) {
	if s == nil {
		return time.Time{}, false
	}
	s.chatsMu.Lock()
	defer s.chatsMu.Unlock()
	started, ok := s.chatStarts[contextName]
	if !ok || started <= 0 {
		return time.Time{}, ok
	}
	return time.UnixMilli(started), true
}

// retainedChatStarted is a retained chat's first-bound time from its start
// record. A chat without one returns the zero time and lists by its last-seen
// time. A damaged record is replaced with that last-seen time, which the
// chat's next bind would also seed. Either outcome is held, so each chat is
// read, and any failure logged, once per runtime.
func (s *messageStore) retainedChatStarted(ctx context.Context, kept messageChatBindingRecord) time.Time {
	if at, ok := s.chatStartedAt(kept.Context); ok {
		return at
	}
	key := s.chatRecordKey(kept)
	started, err := s.readChatStart(ctx, key)
	if errors.Is(err, errMessageChatStartDamaged) && kept.LastSeenUnixMs > 0 {
		started = kept.LastSeenUnixMs
		if err = s.replaceChatStart(key, started); err == nil {
			log.Printf("messages: damaged chat start record replaced with its last-seen time")
		}
	}
	if err != nil {
		log.Printf("messages: chat start record unreadable (%v); listing uses its last-seen time", err)
		started = 0
	}
	s.rememberChatStart(kept.Context, max(started, 0))
	if started <= 0 {
		return time.Time{}
	}
	return time.UnixMilli(started)
}

// checkpointChatSeen writes the chat's last-seen time into its record when
// the record's copy is older than messageChatSeenCheckpoint. Callers run it
// outside the application directory lock. Every binding fact stays; a record
// that changed since this store wrote it is left alone.
func (s *messageStore) checkpointChatSeen(ctx context.Context, account, program, chat string) error {
	key := s.chatKey(account, program, chat)
	s.chatsMu.Lock()
	memo := s.chats[key]
	if memo == nil || time.Duration(memo.seen-memo.durable)*time.Millisecond < messageChatSeenCheckpoint {
		s.chatsMu.Unlock()
		return nil
	}
	expected, seen, generation := memo.kept, memo.seen, memo.write
	s.chatsMu.Unlock()
	if expected.LauncherBox != "" {
		return s.checkpointLauncherChatSeen(ctx, key, expected, seen, generation)
	}
	var written messageChatBindingRecord
	var write uint64
	err := cas.ChangeLimitContext(ctx, s.chatBindingPath(s.chatRecordKey(expected)), messageChatBindingLimit, func(raw []byte) ([]byte, error) {
		if raw == nil {
			return nil, nil
		}
		var kept messageChatBindingRecord
		if err := messageStoredJSON(raw, &kept); err != nil {
			return nil, err
		}
		if !reflect.DeepEqual(kept, expected) || kept.LastSeenUnixMs >= seen {
			return raw, nil
		}
		kept.LastSeenUnixMs = seen
		written, write = kept, s.chatWrites.Add(1)
		return json.Marshal(kept)
	})
	if written.Profile != "" {
		s.forgetRetained()
	}
	if err != nil || written.Profile == "" {
		return err
	}
	s.chatsMu.Lock()
	if memo := s.chats[key]; memo != nil && memo.write < write && reflect.DeepEqual(memo.kept, expected) {
		memo.kept, memo.durable, memo.write = written, written.LastSeenUnixMs, write
	}
	s.chatsMu.Unlock()
	return nil
}

// chatSeen is the runtime's latest observation of a retained chat record.
func (s *messageStore) chatSeen(row messageChatBindingRecord) int64 {
	s.chatsMu.Lock()
	defer s.chatsMu.Unlock()
	if memo := s.chats[s.chatKey(row.Account, row.Program, row.Chat)]; memo != nil && memo.kept.Context == row.Context &&
		memo.kept.LauncherBox == row.LauncherBox {
		return max(row.LastSeenUnixMs, memo.seen)
	}
	return row.LastSeenUnixMs
}

// retainedChats inventories OA's existing chat association records and the
// live rows of the program's verified launcher roster (boxed chats). A
// retained row proves correlation, never that its host is absent or that a
// start is admitted. Legacy rows without native metadata remain undiscovered.
//
// A boxed row lists the vendor chat, its launcher-published title and its
// box, which keeps it out of every start outside that box. A message to it
// waits until its box opens the chat (ruling 2026-11-29 retained chats,
// items 4 and 6).
func (s *messageStore) retainedChats(ctx context.Context, account, program string) ([]messageChatBindingRecord, error) {
	if err := s.verifyMessageStoreOwner(ctx); err != nil {
		return nil, err
	}
	all, err := s.retainedRecords(ctx)
	if err != nil {
		return nil, err
	}
	roster, err := s.launcherRoster(ctx, account, s.launcherProgram(account, program))
	if err != nil {
		// A damaged roster leaves its boxed rows unlisted; every other chat
		// of the program stays listed and reachable.
		log.Printf("messages: launcher roster unreadable (%v); its boxed chats are unlisted", err)
		roster = messageLauncherRoster{}
	}
	rows := []messageChatBindingRecord{}
	replaced := map[string]bool{}
	listed := map[string]bool{}
	succeeded := s.succeededChatKeys()
	for _, kept := range all {
		if kept.Account != account || kept.Program != program || kept.Chat == "" || kept.LauncherBox != "" {
			continue
		}
		kept.LastSeenUnixMs = s.chatSeen(kept)
		original := s.chatContextName(account, program, kept.Chat)
		if kept.Context == nativecli.LegacyChatReplacement(original) {
			replaced[kept.Chat] = true
		}
		listed[kept.Context] = true
		rows = append(rows, kept)
	}
	// A replaced original and a continued chat are history. A successor
	// lists at its predecessor's address.
	for i := range rows {
		original := s.chatContextName(account, program, rows[i].Chat)
		rows[i].Archived = replaced[rows[i].Chat] && rows[i].Context == original || succeeded[s.chatRecordKey(rows[i])]
	}
	for name, chat := range roster.Chats {
		if listed[name] {
			continue
		}
		kept := messageChatBindingRecord{Profile: "messages-chat@1", Owner: s.ownerNonce, Context: name,
			Account: account, Program: program, Chat: chat.VendorChat, Title: chat.Title, LauncherBox: chat.Box, LastSeenUnixMs: chat.Seen}
		kept.LastSeenUnixMs = s.chatSeen(kept)
		rows = append(rows, kept)
	}
	// The live row of an address lists before its history.
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Context != rows[j].Context {
			return rows[i].Context < rows[j].Context
		}
		return !rows[i].Archived && rows[j].Archived
	})
	if err := s.verifyMessageStoreOwner(ctx); err != nil {
		return nil, err
	}
	return rows, nil
}

func (r messageChatBindingRecord) currentLaunch() (*msg.ChatLaunch, error) {
	if r.Launch == nil || r.CwdKey == "" {
		return nil, errors.New("messages: host launch facts missing")
	}
	key, err := messageChatLaunchKey(r.Chat, r.Launch)
	if err != nil {
		return nil, err
	}
	if key != r.CwdKey {
		return nil, errors.New("messages: original host cwd changed")
	}
	copy := *r.Launch
	return &copy, nil
}

// forgetRetained marks the held chat binding records stale after a write.
func (s *messageStore) forgetRetained() {
	s.chatsMu.Lock()
	s.retainedRead = false
	s.inboxHolders = nil
	s.chatsMu.Unlock()
}

// retainedListing is one listing of the sequences folder in flight; callers
// that need the same records wait for it.
type retainedListing struct {
	done   chan struct{}
	writes uint64
	out    []messageChatBindingRecord
	err    error
}

// retainedRecords returns every chat binding record of this store, read from
// the sequences folder once and held until a chat binding record is written.
// One listing runs at a time: a caller that finds one in flight since the
// last write waits for it within its own deadline. A record another owner
// wrote, or one whose name does not match its chat, fails the read as before
// and is never held.
func (s *messageStore) retainedRecords(ctx context.Context) ([]messageChatBindingRecord, error) {
	for {
		s.chatsMu.Lock()
		if s.retainedRead {
			out := make([]messageChatBindingRecord, 0, len(s.retained))
			for _, kept := range s.retained {
				out = append(out, kept)
			}
			s.chatsMu.Unlock()
			return out, nil
		}
		writes := s.chatWrites.Load()
		if l := s.retainedInFlight; l != nil && l.writes == writes {
			s.chatsMu.Unlock()
			select {
			case <-l.done:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			// A listing its own caller abandoned answers nothing for this one.
			if l.err != nil && (errors.Is(l.err, context.Canceled) || errors.Is(l.err, context.DeadlineExceeded)) && ctx.Err() == nil {
				continue
			}
			return slices.Clone(l.out), l.err
		}
		l := &retainedListing{done: make(chan struct{}), writes: writes}
		s.retainedInFlight = l
		s.chatsMu.Unlock()
		l.out, l.err = s.listRetained(ctx, writes)
		s.chatsMu.Lock()
		if s.retainedInFlight == l {
			s.retainedInFlight = nil
		}
		s.chatsMu.Unlock()
		close(l.done)
		return slices.Clone(l.out), l.err
	}
}

// listRetained lists the sequences folder's chat binding records and holds
// them when no chat binding record was written since writes.
func (s *messageStore) listRetained(ctx context.Context, writes uint64) ([]messageChatBindingRecord, error) {
	s.retainedScans.Add(1)
	dir, err := os.Open(filepath.Join(s.dir, "sequences"))
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	read := map[string]messageChatBindingRecord{}
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		entries, err := dir.ReadDir(64)
		if err != nil && err != io.EOF {
			return nil, err
		}
		for _, entry := range entries {
			name := entry.Name()
			if entry.IsDir() || !strings.HasSuffix(name, ".json") ||
				!strings.HasPrefix(name, "chat-") && !strings.HasPrefix(name, "replacement-") {
				continue
			}
			raw, err := cas.ReadLimitContext(ctx, filepath.Join(s.dir, "sequences", name), messageChatBindingLimit)
			if err != nil {
				return nil, err
			}
			var kept messageChatBindingRecord
			if err := messageStoredJSON(raw, &kept); err != nil {
				return nil, err
			}
			if kept.Profile != "messages-chat@1" || kept.Owner != s.ownerNonce || !applicationContextName.MatchString(kept.Context) {
				return nil, errors.New("messages: retained chat binding changed")
			}
			if kept.Chat != "" && name != filepath.Base(s.chatBindingPath(s.chatRecordKey(kept))) ||
				kept.Chat == "" && strings.HasPrefix(name, "replacement-") {
				return nil, errors.New("messages: retained chat key changed")
			}
			read[name] = kept
		}
		if err == io.EOF {
			break
		}
	}
	out := make([]messageChatBindingRecord, 0, len(read))
	for _, kept := range read {
		out = append(out, kept)
	}
	s.chatsMu.Lock()
	// A write during the listing leaves the held copy stale.
	if s.chatWrites.Load() == writes {
		s.retained, s.retainedRead = read, true
		s.inboxHolders = nil
	}
	s.chatsMu.Unlock()
	return out, nil
}

// messageCanonicalChatRequest reports a message addressed to a bound chat's
// own inbox outside any launcher box.
func (s *messageStore) messageCanonicalChatRequest(ctx context.Context) func(string, *messageRecord, *msg.SendRequest) (bool, error) {
	return func(key string, record *messageRecord, request *msg.SendRequest) (bool, error) {
		launcher, err := s.recordToLauncherChat(ctx, key, record, request)
		return !launcher && messageCanonicalChatContext(request.Context), err
	}
}
