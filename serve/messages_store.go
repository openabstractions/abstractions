package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	cas "github.com/openabstractions/abstraction-cas/go"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	watch "github.com/openabstractions/abstraction-watch/go"
)

const messageRecordLimit = 96 << 10
const messageIndexLimit = 4 << 20

var errInvalidExpiredMessage = errors.New("messages: invalid expired record")

// A pair index contains small recoverable pointers, never message bodies.
// The index bounds recent content deduplication metadata. Inbox capacity
// bounds pending delivery. Accepted identities and expiry live separately.
const messageIndexEntries = 4096

type messageActor struct {
	Account, Program, Application, Context string
	ObservedProgram                        string              `json:",omitempty"`
	Remote                                 *messageRemoteActor `json:",omitempty"`
	Chat                                   *messageChatRoute   `json:",omitempty"`
}

// Immutable acceptance provenance. SourceInstance fences reconciliation to
// the actual source occurrence; ReturnContext is routing, never body authority.
// The runtime records a local route only after currentChatRoute showed that
// the sending live connection owns ReturnContext's inbox: same account and
// program, this instance or its successor.
type messageChatRoute struct {
	SourceInstance string
	SourceProcess  string `json:",omitempty"`
	ReturnContext  string
}

func (r *messageChatRoute) occurrence() string {
	if r.SourceProcess != "" {
		return r.SourceProcess
	}
	return r.SourceInstance
}

// fullToolsChat is the sender chat a full-tools rule names for a's
// messages: the chat of a local chat route, which the runtime recorded only
// for the chat the sender's live connection owns, so the rule follows the
// chat when its helper starts again; otherwise the sending connection's own
// context. Records an earlier version accepted carry the same route.
func (a messageActor) fullToolsChat() string {
	if a.Remote == nil && a.Chat != nil {
		return a.Chat.ReturnContext
	}
	return a.Context
}

func (a messageActor) returnContext() string {
	if a.Chat != nil {
		return a.Chat.ReturnContext
	}
	if a.Remote != nil && a.Remote.ReturnContext != "" {
		return a.Remote.ReturnContext
	}
	return a.Context
}

type messageRecord struct {
	Forward                     *messageForwardRoute `json:",omitempty"`
	SenderRemoved               bool                 `json:",omitempty"`
	Lost                        bool                 `json:",omitempty"`
	LostDigest                  string               `json:",omitempty"`
	Profile                     string
	Pair                        string
	Actor                       messageActor
	Receiver                    string
	Token, ID, ContextID        string
	Spec                        []byte // Exact generated SendRequest encoding, preserved through storage.
	AcceptedAt                  int64
	ExpiresUnixMs               int64 `json:"ExpiresAt"`
	Held, Acked, Refused, Alias bool
	Control                     bool
	Terminal                    bool
	TargetKey, TargetToken      string
	Audit                       *messageAuditEntry    `json:",omitempty"`
	AuditDone                   bool                  `json:",omitempty"`
	AuditOutcome                string                `json:",omitempty"`
	WaitingNotice               *messageNotice        `json:",omitempty"`
	WaitingNoticePostFailure    *waitingNoticeFailure `json:",omitempty"`
	PairNoticeDay               int64                 `json:",omitempty"`
	Start                       *messageStartAttempt  `json:",omitempty"`
	Delivery                    *messageDeliveryState `json:",omitempty"`
	// Origin is the chain of question IDs that woke the turn which sent this
	// message, oldest first; empty for a turn OA did not wake.
	Origin []string `json:",omitempty"`
}

type messagePointer struct {
	Key, Token, ID, Context, Content string
	AcceptedAt                       int64
	ExpiresUnixMs                    int64 `json:"ExpiresAt"`
	Pending, Queued, Alias, Expired  bool
	EventVersion                     uint64
	EventChange                      string
	DeliveryReport                   string `json:",omitempty"`
}

type messagePair struct {
	Profile  string
	Pointers []messagePointer
	Starts   []messageStartCharge `json:",omitempty"`
}

// messageStore owns one host's finite operations. Cross-process serialization
// and publication use the existing CAS owner. A callback never waits for a
// message, invokes enrollment or calls policy while holding a CAS lock.
type messageStore struct {
	// launcherFormer maps account and a launcher's program to the program
	// whose roster it keeps using after its app's name moved.
	launcherFormer sync.Map
	// launcherKeep maps account and a launcher's program to the Keep identity
	// its app's enrollment read last found.
	launcherKeep sync.Map
	// carryPassedOver holds the files a carry could not read, each logged
	// once until it is read again.
	carryPassedOver sync.Map
	// chatRetired hears of each retired chat of an app, by the inbox name
	// its full-tools rules name, before its queue is emptied.
	chatRetired func(account, sender, chat string)
	// wakeOffers holds, per wake key, the observing processes its headers
	// offered it to and when.
	wakeOffers messageWakeOffers
	// turnLevels holds each chat's woken turn level.
	turnLevels messageTurnLevels

	mu           sync.RWMutex
	noteMu       sync.Mutex
	noteOwners   map[string]bool
	noteChange   chan struct{}
	eventMu      sync.Mutex // Excludes recovery of a live canonical event reservation.
	noticePostMu sync.Mutex
	noticePosts  map[string]*waitingNoticePost // Owned by this runtime's exclusive state-directory claim.
	dir          string
	ownerNonce   string
	now          func() time.Time
	idNonce      func() (string, error) // Inert allocator entropy seam; nil uses applicationToken.
	boundary     func(string) error     // Inert crash-boundary receiving seam; nil normally.
	inspect      func(string, int)      // Bounded-work receiving observations; nil normally.
	gate         *watch.Gate
	progress     messageProgressChanges
	// accepting holds the tokens of acceptances this runtime runs now. Their
	// queue reservations stay pending until the acceptance publishes them.
	accepting sync.Map
	// retiredAccepting holds the tokens of running acceptances whose chat's
	// queue was retired before they published; they answer that the chat
	// is gone.
	retiredAccepting sync.Map
	expiry           messageExpirySchedule
	audit            *messageAudit
	loopLimit        func(context.Context, string) (int, error)
	loopReportsDirty atomic.Bool
	loopReportMu     sync.Mutex
	loopSweepNext    atomic.Int64
	loopSweepShard   atomic.Uint32
	loopSweepMu      sync.Mutex
	loopSweepCursor  map[string]int
	// wakeIndex maps each projected wake key to its record while the record is
	// retained; messageWakeIndexed bounds it. TurnWake falls back to the
	// durable wake order files after a restart.
	wakeMu    sync.Mutex
	wakeIndex map[string]messageWakeTarget
	// changes counts every gate advance: a stored message, a rights edit or a
	// directory edit. Progress skips a settled record while it is unchanged.
	changes atomic.Uint64
	// chats remembers each chat binding record this store wrote, keyed by its
	// file key, with the runtime's latest observation of the chat. An
	// unchanged renewal reads and writes nothing (messages_chat_store.go).
	chatsMu sync.Mutex
	chats   map[string]*messageChatMemo
	// retained holds every chat binding record of the sequences folder by
	// file name once read; retainedRead says it is current. A write of any
	// chat binding record clears retainedRead, and the next read lists the
	// folder again. Send, listings and the same-app check read it on every
	// call (owner's PC, 0.8.1: 160 records read from disk per call).
	retained     map[string]messageChatBindingRecord
	retainedRead bool
	// retainedInFlight is the listing of the folder under way, if any.
	retainedInFlight *retainedListing
	// retainedScans counts the listings of the sequences folder.
	retainedScans atomic.Uint64
	// inboxHolders indexes retained by account and inbox; nil until built
	// from the held records.
	inboxHolders map[string][]messageChatBindingRecord
	// chatStarts holds each bound chat's first-bound time in Unix
	// milliseconds by canonical context, as its start record holds it.
	chatStarts map[string]int64
	// chatWrites orders chat binding record writes; each is taken under the
	// written record's file lock.
	chatWrites atomic.Uint64
	// chatWrite is an inert seam run before each durable chat binding record
	// write; nil normally. The presence load test slows it.
	chatWrite func()
	// registeredBox reports whether an app's own enabled registration
	// declares a box: the directory's registered boxes. Nil reads none.
	registeredBox func(context.Context, string) bool
}

// advance publishes a change to message waiters and to the progress worker.
func (s *messageStore) advance() {
	s.changes.Add(1)
	s.gate.Advance()
}

func messageDigest(s string) string {
	v := sha256.Sum256([]byte(s))
	return hex.EncodeToString(v[:])
}

func messageTargetValid(key, token string) bool {
	return key == "" && token == "" || oasetup.AgentHex(key, 32) && oasetup.AgentHex(token, 24)
}

func openMessageStore(root string, now func() time.Time) (*messageStore, error) {
	dir := filepath.Join(root, "messages")
	for _, name := range []string{"keys", "pairs", "sequences", "cursors", "expiry", "queues", "ids", "states", "notices", "threads", "starts"} {
		if err := os.MkdirAll(filepath.Join(dir, name), 0700); err != nil {
			return nil, err
		}
	}
	store := &messageStore{dir: dir, now: now, gate: watch.NewGate(watch.DefaultWaiters),
		progress: messageProgressChanges{wake: make(chan struct{}, 1)},
		expiry:   messageExpirySchedule{wake: make(chan struct{}, 1), published: 1}}
	if err := store.initializeOwner(); err != nil {
		return nil, err
	}
	store.loopReportsDirty.Store(true)
	store.progress.publish(false, true) // Recover any retained loop audit once after restart.
	return store, nil
}

func messageStoredJSON(raw []byte, out any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(out); err != nil {
		return err
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return errors.New("messages: trailing stored data")
	}
	return nil
}

func (s *messageStore) key(actor messageActor, key string) string {
	if actor.Remote != nil {
		return messageDigest(actor.Account + "\x00" + actor.Program + "\x00" + actor.Remote.Namespace + "\x00" + actor.Context + "\x00" + key)
	}
	return messageDigest(actor.Account + "\x00" + actor.Program + "\x00" + actor.Context + "\x00" + key)
}

func (s *messageStore) recordPath(key string) string {
	return filepath.Join(s.dir, "keys", key+".json")
}

func (s *messageStore) pairPath(actor messageActor, receiver string) string {
	return filepath.Join(s.dir, "pairs", messagePairKey(actor, receiver)+".json")
}

func messageReceiverScope(actor messageActor, receiver string) string {
	if actor.Remote != nil {
		return actor.Remote.ReceiverKey
	}
	return receiver
}

func messagePairKey(actor messageActor, receiver string) string {
	return messageDigest(actor.Account + "\x00" + actor.Program + "\x00" + messageReceiverScope(actor, receiver))
}

func (s *messageStore) readRecord(ctx context.Context, key string) (*messageRecord, error) {
	if s.inspect != nil {
		s.inspect("record_read", 1)
	}
	if !oasetup.AgentHex(key, 32) {
		return nil, errors.New("messages: invalid stored key")
	}
	raw, err := cas.ReadLimitContext(ctx, s.recordPath(key), messageRecordLimit)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if raw == nil {
		return nil, nil
	}
	var r messageRecord
	var profile struct{ Profile string }
	if err = json.Unmarshal(raw, &profile); err != nil {
		return nil, err
	}
	if profile.Profile == "messages-expired@1" {
		var tombstone messageExpiredRecord
		if err = messageStoredJSON(raw, &tombstone); err != nil || !oasetup.AgentHex(tombstone.Token, 24) || tombstone.ExpiresUnixMs > s.now().UnixMilli() && !tombstone.Lost || !messageTargetValid(tombstone.TargetKey, tombstone.TargetToken) || tombstone.Lost && (!oasetup.AgentHex(tombstone.LostDigest, 32) || tombstone.Delivery == nil || tombstone.Delivery.State == msg.DeliveryQueued) {
			return nil, errInvalidExpiredMessage
		}
		return &messageRecord{Profile: tombstone.Profile, Pair: tombstone.Pair, Token: tombstone.Token, ID: tombstone.ID, ContextID: tombstone.ContextID, AcceptedAt: tombstone.AcceptedAt, ExpiresUnixMs: tombstone.ExpiresUnixMs, Alias: tombstone.Alias, Control: tombstone.Control, Terminal: tombstone.Terminal, TargetKey: tombstone.TargetKey, TargetToken: tombstone.TargetToken, Audit: tombstone.Audit, AuditDone: tombstone.AuditDone, AuditOutcome: tombstone.AuditOutcome, Start: tombstone.Start, Delivery: tombstone.Delivery, Lost: tombstone.Lost, LostDigest: tombstone.LostDigest, Actor: tombstone.Actor, Held: tombstone.Held, Refused: tombstone.Refused, SenderRemoved: tombstone.SenderRemoved, WaitingNoticePostFailure: tombstone.WaitingNoticePostFailure}, nil
	}
	if profile.Profile == messageForwardProfile {
		return readForwardRecord(raw, key)
	}
	if err = messageStoredJSON(raw, &r); err != nil || r.Profile != "messages-record@1" || r.Forward != nil || !oasetup.AgentHex(r.Token, 24) || !oasetup.AgentHex(r.Pair, 32) || r.ID == "" || r.ContextID == "" || r.AcceptedAt <= 0 || r.ExpiresUnixMs <= r.AcceptedAt || !messageTargetValid(r.TargetKey, r.TargetToken) {
		return nil, errors.New("messages: invalid canonical record")
	}
	request, err := decodeRetainedMessageRequest(r.Spec)
	if err != nil || request.ExpiresUnixMs != r.ExpiresUnixMs || s.key(r.Actor, request.IdempotencyKey) != key || r.Control != (request.Withdraw != "") || (r.Terminal && !r.Control && request.Kind != msg.KindReply) {
		return nil, errors.New("messages: invalid canonical spec")
	}
	if r.Actor.Chat != nil && (r.Actor.Remote != nil || r.Actor.Chat.SourceInstance == "" || len(r.Actor.Chat.SourceInstance) > 128 || !applicationContextName.MatchString(r.Actor.Chat.ReturnContext)) {
		return nil, errors.New("messages: invalid canonical chat route")
	}
	if r.Actor.Chat != nil && r.Actor.Chat.SourceProcess != "" && !oasetup.AgentHex(r.Actor.Chat.SourceProcess, 32) {
		return nil, errors.New("messages: invalid native source lifetime")
	}
	if !validMessageOrigin(r.Origin) {
		return nil, errors.New("messages: invalid origin chain")
	}
	if r.Start != nil && !validMessageStart(r.Start, request.Kind) {
		return nil, errors.New("messages: invalid startup attempt")
	}
	if remote := r.Actor.Remote; remote != nil {
		if request.Origin == nil || remote.ReturnContext != request.Origin.ReturnContext || remote.ReturnContext != "" && !applicationContextName.MatchString(remote.ReturnContext) {
			return nil, errors.New("messages: invalid remote return route")
		}
		if (remote.ReceiverKey == "" || len(remote.ReceiverKey) > 256) || !validPairingHex(remote.PeerKey, 32) || !validPairingHex(remote.LocalKey, 32) || remote.PeerKey == remote.LocalKey || !validPairingHex(remote.Generation, 32) || !validPairingHex(remote.Namespace, 32) || r.Actor.Program != "remote:"+remote.PeerKey || r.Actor.ObservedProgram != "" || request.PeerKey != remote.LocalKey || request.Origin == nil || request.Origin.Namespace != remote.Namespace || request.Origin.Application != r.Actor.Application || !providerName.MatchString(r.Actor.Application) || len(remote.ProgramLabel) > 256 || nativeMessageHeader(remote.ProgramLabel) != remote.ProgramLabel {
			return nil, errors.New("messages: invalid remote provenance")
		}
		if request.PairingEpoch != remote.Generation {
			return nil, errors.New("messages: canonical pairing generation mismatch")
		}
		if r.Pair != messagePairKey(r.Actor, r.Receiver) || r.Control || request.WithdrawReference != nil || r.TargetKey != "" || r.TargetToken != "" {
			return nil, errors.New("messages: invalid remote receiver or foreign correlation")
		}
	} else if request.PeerKey != "" || request.Origin != nil || request.PairingEpoch != "" || request.ReplyReference != nil || request.WithdrawReference != nil {
		return nil, errors.New("messages: remote fields in local record")
	}
	return &r, nil
}

func readMessagePair(raw []byte) (messagePair, error) {
	p := messagePair{Profile: "messages-pair@1", Pointers: []messagePointer{}}
	if raw == nil {
		return p, nil
	}
	// Published pair files also carry the retired pause fields. Read them
	// as inert JSON so neither their value nor their absence gates Send.
	stored := struct {
		*messagePair
		Hour, Count, Day, Exhaustions, Paused, PausedUntil, ResumedAt, Chats json.RawMessage
	}{messagePair: &p}
	if err := messageStoredJSON(raw, &stored); err != nil || p.Profile != "messages-pair@1" || p.Pointers == nil || len(p.Pointers) > messageIndexEntries {
		return p, errors.New("messages: invalid pair index")
	}
	seen := map[string]bool{}
	if len(p.Starts) > messageIndexEntries {
		return p, errors.New("messages: invalid startup charges")
	}
	for _, charge := range p.Starts {
		if !oasetup.AgentHex(charge.Key, 32) || !oasetup.AgentHex(charge.Token, 24) || charge.At <= 0 || seen[charge.Token] {
			return p, errors.New("messages: invalid startup charge")
		}
		seen[charge.Token] = true
	}
	seen = map[string]bool{}
	for _, ref := range p.Pointers {
		if !oasetup.AgentHex(ref.Key, 32) || ref.Token == "" || ref.ID == "" || seen[ref.Token] || ref.ExpiresUnixMs <= ref.AcceptedAt {
			return p, errors.New("messages: invalid pair pointer")
		}
		seen[ref.Token] = true
	}
	return p, nil
}

func (s *messageStore) at(boundary string) error {
	if s.boundary != nil {
		return s.boundary(boundary)
	}
	return nil
}

func (s *messageStore) sequence(ctx context.Context, actor messageActor) (string, error) {
	var next uint64
	// One account-owned sequence also orders each sender and prevents a reused
	// registration label or native-image replacement from reusing an old ID.
	path := filepath.Join(s.dir, "sequences", messageDigest(actor.Account)+".json")
	err := cas.ChangeLimitContext(ctx, path, 4096, func(raw []byte) ([]byte, error) {
		if raw != nil {
			if err := messageStoredJSON(raw, &next); err != nil {
				return nil, err
			}
		}
		if next == ^uint64(0) {
			return nil, errors.New("messages: sequence exhausted")
		}
		next++
		return json.Marshal(next)
	})
	if err != nil {
		return "", err
	}
	// Pairing can survive a Messages reset. The existing counter orders this
	// store's allocations; randomness prevents an old qualified locator from
	// naming a later acceptance after that counter is reset.
	nonceSource := s.idNonce
	if nonceSource == nil {
		nonceSource = applicationToken
	}
	nonce, err := nonceSource()
	if err != nil {
		return "", err
	}
	if !oasetup.AgentHex(nonce, 24) {
		return "", errors.New("messages: id randomness unavailable")
	}
	return actor.Application + "-" + strconv.FormatUint(next, 10) + "-" + nonce[:32], nil
}

func messageReceipt(r *messageRecord) msg.SendResult {
	out := msg.SendResult{Outcome: msg.OutcomeSent, MessageID: r.ID, ContextID: r.ContextID, AwaitingPermission: r.Held}
	if r.Actor.Remote != nil {
		out.Reference = &msg.MessageRef{OwnerPeerKey: r.Actor.Remote.LocalKey, MessageID: r.ID}
	}
	return out
}

func messageSame(r *messageRecord, actor messageActor, spec []byte) bool {
	// Kept-image canonical Program/context owns the key. Registration labels,
	// caller spelling and the target's later rebindings do not retarget or
	// invalidate an already accepted receipt; its original provenance stays.
	chatSame := r.Actor.Chat == nil && actor.Chat == nil || r.Actor.Chat != nil && actor.Chat != nil && r.Actor.Chat.ReturnContext == actor.Chat.ReturnContext && (r.Actor.Chat.SourceProcess != "" && actor.Chat.SourceProcess != "" && r.Actor.Chat.SourceProcess == actor.Chat.SourceProcess || (r.Actor.Chat.SourceProcess == "" || actor.Chat.SourceProcess == "") && r.Actor.Chat.SourceInstance == actor.Chat.SourceInstance)
	return r.Actor.Account == actor.Account && r.Actor.Program == actor.Program && r.Actor.Context == actor.Context && chatSame && (messageRequestBytesEqual(r.Spec, spec) || r.Lost && messageRequestDigestMatches(r.LostDigest, spec) || r.Forward != nil && messageRequestDigestMatches(r.Forward.Digest, spec))
}

// messageHeldPairLimit is how many messages one sender may have waiting for
// the person's permission to message one receiver.
const messageHeldPairLimit = 5

// messageHeldPairFullReason refuses a send while the sender already has
// messageHeldPairLimit messages waiting for the person's permission answer.
const messageHeldPairFullReason = "permission_pending"

// heldPairFull reports whether the pair already has messageHeldPairLimit
// unexpired messages waiting for the person's permission. It reads the
// pair's unexpired messages, newest first, and stops at the limit.
func (s *messageStore) heldPairFull(ctx context.Context, p *messagePair, now int64) (bool, error) {
	count := 0
	for i := len(p.Pointers) - 1; i >= 0 && count < messageHeldPairLimit; i-- {
		ref := p.Pointers[i]
		if ref.Alias || !ref.Queued || ref.ExpiresUnixMs <= now {
			continue
		}
		r, err := s.recordForPointer(ctx, ref)
		if err != nil {
			return false, err
		}
		if r == nil || r.Token != ref.Token || !r.Held || r.Refused || r.Lost || r.Alias || r.Control {
			continue
		}
		state, err := s.currentState(ctx, ref.Key, r)
		if errors.Is(err, errMessageStateInvalid) {
			continue
		}
		if err != nil {
			return false, err
		}
		if state.Held && !state.Refused {
			count++
		}
	}
	return count >= messageHeldPairLimit, nil
}

// recoverPair runs before fresh admission under this pair's CAS lock. Missing
// pending records are canceled; their original publisher must recheck the
// reservation under this same lock before publishing. A completed canonical
// record repairs a lost index update. Only pending/current queue records are
// read; acknowledged retained history stays in compact pointer metadata.
func (s *messageStore) recoverPair(ctx context.Context, p *messagePair, now int64) error {
	if s.inspect != nil {
		s.inspect("pair_pointers", len(p.Pointers))
	}
	out := p.Pointers[:0]
	for _, ref := range p.Pointers {
		if _, running := s.accepting.Load(ref.Token); ref.Pending && running {
			// An acceptance of this runtime is between its reservation and
			// its publication; it publishes or removes the pointer itself.
			out = append(out, ref)
			continue
		}
		if ref.Pending {
			r, err := s.recordForPointer(ctx, ref)
			if err != nil {
				return err
			}
			if r == nil || r.Token != ref.Token {
				if ref.ExpiresUnixMs <= now {
					ref.Queued = false
					if !ref.Pending && now-ref.AcceptedAt < int64(time.Hour/time.Millisecond) {
						out = append(out, ref)
					}
					continue
				}
				if !ref.Pending {
					return errors.New("messages: accepted pointer lost canonical record")
				}
				slog.Warn("messages: pair drops a pending reservation", "pid", os.Getpid(), "store", fmt.Sprintf("%p", s), "token", shortToken(ref.Token))
				continue
			}
			ref.Pending = false
			ref.Queued = !r.Lost && !r.Control && !r.Acked && !r.Refused && r.ExpiresUnixMs > now
			ref.Alias = r.Alias
		}
		if ref.Alias {
			continue
		}
		if ref.ExpiresUnixMs <= now {
			ref.Queued = false
			if now-ref.AcceptedAt >= int64(time.Hour/time.Millisecond) {
				continue
			}
		}
		out = append(out, ref)
	}
	p.Pointers = out
	// Launch attempts retain their own hour-sized resource budget.
	starts := p.Starts[:0]
	hour := now / time.Hour.Milliseconds()
	for _, charge := range p.Starts {
		if charge.At/time.Hour.Milliseconds() == hour {
			starts = append(starts, charge)
		}
	}
	p.Starts = starts
	return nil
}

func (s *messageStore) expireRecord(ctx context.Context, ref messagePointer) error {
	var deliveryErr error
	if s.inspect != nil {
		s.inspect("expire_record", 1)
	}
	// A bounded tombstone retains no subject/body/key. A later expired-key reuse
	// replaces it through the canonical record CAS; old pointer tokens cannot
	// expire that new acceptance.
	before, err := s.recordForPointer(ctx, ref)
	if err != nil {
		return err
	}
	if before != nil && before.Token == ref.Token && before.Forward != nil {
		// Forwarding custody contains no body. Observation runs after this expiry
		// transaction releases its head, through the existing progress roster.
		return nil
	}
	if before != nil && before.Token == ref.Token && before.Delivery != nil && !before.Delivery.Reported {
		if err := s.finishDelivery(ctx, ref.Key, ref.Token, before.Delivery.State, before.Delivery.Reason); err != nil {
			deliveryErr = err
		}
		before, err = s.readRecord(ctx, ref.Key)
		if err != nil {
			return err
		}
	}
	if before != nil && before.Token == ref.Token && before.Delivery == nil && before.ExpiresUnixMs <= s.now().UnixMilli() && before.Profile == "messages-record@1" && !before.Alias && !before.Control && (s.questionAnswered(ctx, ref.Key, before) || s.handedToReceiver(ctx, ref.Key, ref.Token)) {
		// A question its receiver answered reached it before expiry, as did a
		// body a Wait returned to the receiving inbox's owner (owner R34,
		// 2026-11-12: a note the receiving assistant acted on expired undelivered
		// because the model never passed the page's cursor back).
		if err := s.finishAnsweredDelivery(ctx, ref.Key, ref.Token); err != nil {
			deliveryErr = err
		}
		before, err = s.readRecord(ctx, ref.Key)
		if err != nil {
			return err
		}
	}
	if before != nil && before.Token == ref.Token && before.ExpiresUnixMs <= s.now().UnixMilli() && before.Profile == "messages-record@1" && !before.Alias && !before.Control {
		if err := s.finishDelivery(ctx, ref.Key, ref.Token, msg.DeliveryUndelivered, msg.UndeliveredReasonExpired); err != nil {
			if errors.Is(err, errMessageStateInvalid) {
				err = s.finishDelivery(ctx, ref.Key, ref.Token, msg.DeliveryUndelivered, msg.UndeliveredReasonLost)
			}
			deliveryErr = err
		}
		before, err = s.readRecord(ctx, ref.Key)
		if err != nil {
			return err
		}
		if deliveryErr != nil && (before == nil || before.Delivery == nil) {
			return deliveryErr
		}
	}
	terminal := false
	var audit *messageAuditEntry
	if before != nil && before.Token == ref.Token {
		if before.Audit != nil {
			audit, err = s.auditProjection(ctx, ref.Key, before)
			if err != nil {
				return err
			}
		}
		terminal, err = s.retainTerminal(ctx, before, ref.Key)
		if err != nil {
			if !(before.Delivery != nil && before.Delivery.State == msg.DeliveryUndelivered && before.Delivery.Reason == msg.UndeliveredReasonLost && errors.Is(err, errMessageStateInvalid)) {
				return err
			}
		}
	}
	expired := false
	err = cas.ChangeLimitContext(ctx, s.recordPath(ref.Key), messageRecordLimit, func(raw []byte) ([]byte, error) {
		if raw == nil {
			return nil, nil
		}
		var r messageRecord
		if err := messageStoredJSON(raw, &r); err != nil {
			return nil, err
		}
		if r.Token != ref.Token {
			return raw, nil
		}
		if r.Profile == "messages-expired@1" {
			return raw, nil
		}
		if r.ExpiresUnixMs > s.now().UnixMilli() {
			return nil, errors.New("messages: expiry hint precedes canonical retention")
		}
		if audit != nil {
			r.Audit = audit
			r.AuditDone = r.AuditDone && (r.AuditOutcome == audit.Outcome || r.AuditOutcome == "" && before.Audit.Outcome == audit.Outcome)
		}
		var pendingNoticeFailure *waitingNoticeFailure
		if waitingNoticeFailurePending(&r) {
			pendingNoticeFailure = r.WaitingNoticePostFailure
		}
		expired = !r.Alias
		return json.Marshal(messageExpiredRecord{Profile: "messages-expired@1", Pair: r.Pair, Token: r.Token, ID: r.ID, AcceptedAt: r.AcceptedAt, ExpiresUnixMs: r.ExpiresUnixMs, Alias: r.Alias, Control: r.Control, Terminal: terminal, TargetKey: r.TargetKey, TargetToken: r.TargetToken, Audit: r.Audit, AuditDone: r.AuditDone, AuditOutcome: r.AuditOutcome, Start: r.Start, Delivery: r.Delivery, Actor: r.Actor, ContextID: r.ContextID, Held: r.Held, Refused: r.Refused, SenderRemoved: r.SenderRemoved, WaitingNoticePostFailure: pendingNoticeFailure})
	})
	if errors.Is(err, cas.ErrNoValue) {
		return s.expireWakeOrder(ctx, ref.Key, ref.Token) // Abandoned reservation published no body.
	}
	if err == nil {
		if expired {
			s.progressRecordChanged(ctx, ref.Key, ref.Token)
		}
		if err := s.expireWakeOrder(ctx, ref.Key, ref.Token); err != nil {
			return err
		}
		return deliveryErr
	}
	return err
}

type messageExpiredRecord struct {
	SenderRemoved                       bool                  `json:",omitempty"`
	Held, Refused                       bool                  `json:",omitempty"`
	Lost                                bool                  `json:",omitempty"`
	LostDigest                          string                `json:",omitempty"`
	Actor                               messageActor          `json:",omitempty"`
	Delivery                            *messageDeliveryState `json:",omitempty"`
	Start                               *messageStartAttempt  `json:",omitempty"`
	Profile, Pair, Token, ID, ContextID string
	AcceptedAt                          int64
	ExpiresUnixMs                       int64 `json:"ExpiresAt"`
	Alias                               bool
	Control, Terminal                   bool
	TargetKey, TargetToken              string
	Audit                               *messageAuditEntry    `json:",omitempty"`
	AuditDone                           bool                  `json:",omitempty"`
	AuditOutcome                        string                `json:",omitempty"`
	WaitingNoticePostFailure            *waitingNoticeFailure `json:",omitempty"`
}

// accept receives facts already admitted by the native/registration/policy
// owners. It publishes no process, question or grant. A canonical record is
// the only acceptance authority; indices and sequence reservations are hints.
func (s *messageStore) accept(ctx context.Context, actor messageActor, receiver string, request msg.SendRequest, held bool, contextID string) msg.SendResult {
	return s.acceptReply(ctx, actor, receiver, request, held, contextID, nil)
}

func (s *messageStore) acceptReply(ctx context.Context, actor messageActor, receiver string, request msg.SendRequest, held bool, contextID string, question *messageReplyTarget) msg.SendResult {
	key := s.key(actor, request.IdempotencyKey)
	formerKey, former, formerRecord, err := s.sendRecord(ctx, actor, request.IdempotencyKey)
	if err != nil {
		return s.refusedAccept("send_record", err, msg.SendResult{Outcome: msg.OutcomeUnknown})
	}
	if formerKey != key {
		// The sender's app moved since it first sent under this key: the
		// retry answers that send's receipt.
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.acceptRecord(ctx, former, receiver, request, held, contextID, question, formerKey, formerRecord)
	}
	// Native admission verifies the source and current return route before
	// calling the store. Require a proven process occurrence for typed notes.
	typed := actor.Chat
	freshNoteOwner := actor.Remote == nil && (typed == nil || typed.SourceInstance != "" && len(typed.SourceInstance) <= 128 && oasetup.AgentHex(typed.SourceProcess, 32) && applicationContextName.MatchString(typed.ReturnContext))
	if request.Kind == msg.KindNote && !held && question == nil && request.Withdraw == "" && freshNoteOwner {
		result, handled := s.acceptFreshNote(ctx, actor, receiver, request, contextID, key)
		if handled {
			return result
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	old, err := s.readRecord(ctx, key)
	if err != nil {
		return s.refusedAccept("record_read", err, msg.SendResult{Outcome: msg.OutcomeUnknown})
	}
	return s.acceptRecord(ctx, actor, receiver, request, held, contextID, question, key, old)
}

func (s *messageStore) acceptFreshNote(ctx context.Context, actor messageActor, receiver string, request msg.SendRequest, contextID, key string) (msg.SendResult, bool) {
	// Pair and inbox reservations can be recovered before a canonical write.
	// Acquire all ownership before taking the shared store lock. Release
	// both before retrying an existing receipt through exclusive custody.
	keys := [3]string{
		"key\x00" + key,
		"pair\x00" + messagePairKey(actor, receiver),
		"queue\x00" + s.queuePath(actor.Account, receiver, request.Context),
	}
	owned, err := s.reserveNoteOwners(ctx, keys)
	if err != nil {
		return s.refusedAccept("note_owners", err, msg.SendResult{Outcome: msg.OutcomeUnknown}), true
	}
	if !owned {
		return msg.SendResult{}, false
	}
	defer s.releaseNoteOwners(keys)
	s.mu.RLock()
	defer s.mu.RUnlock()
	old, err := s.readRecord(ctx, key)
	if err != nil {
		return s.refusedAccept("note_record_read", err, msg.SendResult{Outcome: msg.OutcomeUnknown}), true
	}
	if old != nil {
		return msg.SendResult{}, false
	}
	return s.acceptRecord(ctx, actor, receiver, request, false, contextID, nil, key, nil), true
}

func (s *messageStore) reserveNoteOwners(ctx context.Context, keys [3]string) (bool, error) {
	const maxActiveNotes = 64
	for {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		s.noteMu.Lock()
		if len(s.noteOwners) >= 3*maxActiveNotes {
			s.noteMu.Unlock()
			return false, nil
		}
		if !s.noteOwners[keys[0]] && !s.noteOwners[keys[1]] && !s.noteOwners[keys[2]] {
			if s.noteOwners == nil {
				s.noteOwners = make(map[string]bool)
			}
			for _, key := range keys {
				s.noteOwners[key] = true
			}
			s.noteMu.Unlock()
			return true, nil
		}
		if s.noteChange == nil {
			s.noteChange = make(chan struct{})
		}
		changed := s.noteChange
		s.noteMu.Unlock()
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-changed:
		}
	}
}

func (s *messageStore) releaseNoteOwners(keys [3]string) {
	s.noteMu.Lock()
	defer s.noteMu.Unlock()
	for _, key := range keys {
		delete(s.noteOwners, key)
	}
	if s.noteChange != nil {
		close(s.noteChange)
		s.noteChange = nil
	}
}

func (s *messageStore) acceptRecord(ctx context.Context, actor messageActor, receiver string, request msg.SendRequest, held bool, contextID string, question *messageReplyTarget, key string, old *messageRecord) msg.SendResult {
	unknown := msg.SendResult{Outcome: msg.OutcomeUnknown}
	spec := msg.EncodeSendRequest(&request)
	var err error
	now := s.now().UnixMilli()
	if old != nil && old.ExpiresUnixMs <= now && old.Audit != nil {
		s.queueLegacyMessageStart(key, old)
		entry, e := s.auditProjection(ctx, key, old)
		if e != nil || old.AuditOutcome != entry.Outcome && !(old.AuditOutcome == "" && old.Audit.Outcome == entry.Outcome) {
			return s.refusedAccept("expired_audit_projection", e, unknown)
		}
	}
	// Pending metadata must survive expired-key reuse until its attributed log
	// append is confirmed. The host repairs it outside native/CAS admission.
	if old != nil && old.ExpiresUnixMs <= now && (old.Audit != nil && !old.AuditDone || messageStartAuditPending(old.Audit, old.Start)) {
		return s.refusedAccept("expired_audit_pending", nil, unknown)
	}
	if old != nil && old.ExpiresUnixMs <= now && old.Delivery != nil && !old.Delivery.Reported {
		return s.refusedAccept("expired_delivery_unreported", nil, unknown)
	}
	if old != nil && old.ExpiresUnixMs <= now && (waitingNoticeFailurePending(old) || s.waitingNoticePosting(key, old.Token)) {
		return s.refusedAccept("expired_waiting_notice", nil, unknown)
	}
	if old != nil && old.ExpiresUnixMs > now {
		if !messageSame(old, actor, spec) {
			return msg.SendResult{Outcome: msg.OutcomeConflict}
		}
		if err := s.retainAcceptedRoute(ctx, key, old); err != nil {
			return s.refusedAccept("retain_route", err, unknown)
		}
		return messageReceipt(old)
	}
	launcherTarget := request.Withdraw == "" && s.requestToLauncherChat(ctx, &request)
	if launcherTarget {
		_, err := s.launcherDeliveryTarget(ctx, actor.Account, receiver, request.Context)
		if errors.Is(err, errMessageChatRetired) {
			return retiredLauncherSendResult(held)
		}
		if err != nil {
			return s.refusedAccept("launcher_target", err, unknown)
		}
	}
	if old != nil {
		if _, err = s.retainTerminal(ctx, old, key); err != nil {
			return s.refusedAccept("retain_terminal", err, unknown)
		}
		if !oasetup.AgentHex(old.Pair, 32) {
			return s.refusedAccept("old_pair_invalid", nil, unknown)
		}
		// Resolve the old pointer before this expired key can be reused for a
		// different pair. This happens before taking the new pair's lock.
		if err = cas.ChangeLimitContext(ctx, filepath.Join(s.dir, "pairs", old.Pair+".json"), messageIndexLimit, func(raw []byte) ([]byte, error) {
			p, err := readMessagePair(raw)
			if err != nil {
				return nil, err
			}
			if err = s.recoverPair(ctx, &p, now); err != nil {
				return nil, err
			}
			return json.Marshal(p)
		}); err != nil {
			return s.refusedAccept("old_pair_recover", err, unknown)
		}
	}
	if request.ExpiresUnixMs <= now || request.ExpiresUnixMs > now+int64(7*24*time.Hour/time.Millisecond) {
		return msg.SendResult{Outcome: msg.OutcomeInvalid}
	}
	loop := s.prepareMessageLoop(ctx, actor, receiver, request, contextID, held)
	id, err := s.sequence(ctx, actor)
	if err != nil {
		return s.refusedAccept("sequence", err, msg.SendResult{Outcome: msg.OutcomeUnavailable})
	}
	if s.at("id_reserved") != nil {
		return s.refusedAccept("id_reserved", nil, unknown)
	}
	if contextID == "" {
		contextID = id
	}
	token, err := applicationToken()
	if err != nil {
		return s.refusedAccept("token", err, msg.SendResult{Outcome: msg.OutcomeUnavailable})
	}
	s.accepting.Store(token, struct{}{})
	defer func() {
		s.accepting.Delete(token)
		s.retiredAccepting.Delete(token)
	}()
	contentRequest := request
	contentRequest.IdempotencyKey = "content"
	contentSpec := msg.EncodeSendRequest(&contentRequest)
	content := messageDigest(actor.Context + "\x00" + string(contentSpec))
	priorSpec, _ := messageRenameRetained(contentSpec, false)
	priorContent := messageDigest(actor.Context + "\x00" + string(priorSpec))
	if actor.Chat != nil {
		content = messageDigest(content + "\x00" + actor.Chat.occurrence() + "\x00" + actor.Chat.ReturnContext)
		priorContent = messageDigest(priorContent + "\x00" + actor.Chat.occurrence() + "\x00" + actor.Chat.ReturnContext)
	}
	ref := messagePointer{Key: key, Token: token, ID: id, Context: request.Context, Content: content, AcceptedAt: now, ExpiresUnixMs: request.ExpiresUnixMs, Pending: true, Queued: true}
	if request.Withdraw != "" {
		ref.Queued = false
	}
	path := s.pairPath(actor, receiver)
	result := unknown
	reserved, heldFull := false, false
	var original *messageRecord
	err = cas.ChangeLimitContext(ctx, path, messageIndexLimit, func(raw []byte) ([]byte, error) {
		p, err := readMessagePair(raw)
		if err != nil {
			return nil, err
		}
		if err = s.recoverPair(ctx, &p, now); err != nil {
			return nil, err
		}
		for _, prior := range p.Pointers {
			if (prior.Content == content || prior.Content == priorContent) && prior.ExpiresUnixMs > now && now-prior.AcceptedAt < int64(10*time.Minute/time.Millisecond) {
				r, err := s.readRecord(ctx, prior.Key)
				if err != nil || r == nil {
					return nil, errors.New("messages: content replay unavailable")
				}
				original = r
				break
			}
		}
		if held && original == nil && request.Withdraw == "" {
			if heldFull, err = s.heldPairFull(ctx, &p, now); err != nil {
				return nil, err
			}
			if heldFull {
				return json.Marshal(p)
			}
		}
		if len(p.Pointers) >= messageIndexEntries {
			// The existing exact-key receipt and receive queue are independent.
			// Evict old deduplication metadata to keep fresh work admissible.
			dropped := false
			for i, prior := range p.Pointers {
				if !prior.Pending {
					p.Pointers = append(p.Pointers[:i], p.Pointers[i+1:]...)
					dropped = true
					break
				}
			}
			if !dropped {
				return nil, errors.New("messages: pair publication reservations unavailable")
			}
		}
		if original != nil {
			ref.Alias, ref.Queued = true, false
			ref.ID = original.ID
			ref.ExpiresUnixMs = original.ExpiresUnixMs
		}
		p.Pointers = append(p.Pointers, ref)
		reserved = true
		return json.Marshal(p)
	})
	if err == nil && heldFull {
		return msg.SendResult{Outcome: msg.OutcomeForbidden, Reason: messageHeldPairFullReason}
	}
	if err != nil || !reserved {
		return s.refusedAccept("pair_reservation", err, result)
	}
	if original == nil && request.Withdraw == "" {
		queued, err := s.reserveQueue(ctx, actor, receiver, ref, held)
		if err != nil {
			return s.refusedAccept("reserve_queue", err, unknown)
		}
		if !queued {
			return msg.SendResult{Outcome: msg.OutcomeExhausted, RetryAfterMs: 1000}
		}
	}
	if s.at("reserved") != nil {
		return s.refusedAccept("reserved", nil, unknown)
	}
	accepted := &messageRecord{Profile: "messages-record@1", Pair: messagePairKey(actor, receiver), Actor: actor, Receiver: receiver, Token: token, ID: id, ContextID: contextID, Spec: spec, AcceptedAt: now, ExpiresUnixMs: request.ExpiresUnixMs, Held: held}
	accepted.Control = request.Withdraw != ""
	if actor.Remote == nil {
		accepted.Origin = messageOriginFrom(ctx)
	}
	accepted.Terminal = accepted.Control || (request.Kind == msg.KindReply && !held)
	if question != nil {
		accepted.TargetKey, accepted.TargetToken = question.key, question.token
	}
	if original != nil {
		accepted.ID, accepted.ContextID = original.ID, original.ContextID
		accepted.ExpiresUnixMs, accepted.Held, accepted.Alias = original.ExpiresUnixMs, original.Held, true
		accepted.Terminal = original.Terminal
		accepted.TargetKey, accepted.TargetToken = "", ""
	}
	if s.audit != nil && !accepted.Alias && !accepted.Control {
		accepted.Audit, err = s.audit.prepare(accepted)
		if err != nil {
			return s.refusedAccept("audit_prepare", err, unknown)
		}
	}
	if question != nil && !accepted.Alias {
		if err = s.reserveReply(ctx, question, key, token); err != nil {
			return s.refusedAccept("reply_reserve", err, unknown)
		}
		if err = s.at("reply_reserved"); err != nil {
			return s.refusedAccept("reply_reserved", err, unknown)
		}
	}
	committed, attempted, visible := false, false, false
	// The launcher marker goes before the record: a marker without its
	// record is inert, and a record never lacks the kind it was accepted as.
	if launcherTarget {
		// A send that does not commit takes its marker away again, unless
		// its record was written and recovery may still finish it.
		defer func() {
			if !visible {
				s.dropLauncherMarker(ctx, key, token)
			}
		}()
		if err := s.markLauncherMessage(ctx, key, token); err != nil {
			return s.refusedAccept("launcher_mark", err, unknown)
		}
		if s.at("launcher_marked") != nil {
			return s.refusedAccept("launcher_marked", nil, unknown)
		}
	}
	defer func() {
		if accepted.Alias || !committed && !attempted {
			return
		}
		if !visible {
			s.progress.verifyAcceptance(key, accepted.Token)
		}
		if !committed {
			return
		}
		s.progress.publish(false, false,
			messageExpiryIdentity{key, accepted.Token},
			messageExpiryIdentity{accepted.TargetKey, accepted.TargetToken},
		)
	}()
	loopReplies := 0
	err = cas.ChangeLimitContext(ctx, path, messageIndexLimit, func(raw []byte) ([]byte, error) {
		p, err := readMessagePair(raw)
		if err != nil {
			return nil, err
		}
		index := -1
		for i := range p.Pointers {
			if p.Pointers[i].Token == token && p.Pointers[i].Pending {
				index = i
				break
			}
		}
		if index < 0 {
			return nil, errors.New("messages: reservation reconciled before publication")
		}
		if err = s.at("before_record"); err != nil {
			return nil, err
		}
		if s.now().UnixMilli() >= request.ExpiresUnixMs {
			return nil, errors.New("messages: reservation expired before publication")
		}
		publish := func() error {
			finish, err := s.beginExpiryPublication(ctx, ref)
			if err != nil {
				return err
			}
			defer finish()
			if err := s.at("expiry_linked"); err != nil {
				return err
			}
			if !accepted.Alias {
				if err := s.publishID(ctx, accepted, key); err != nil {
					return err
				}
			}
			writeRecord := func() error {
				err := cas.ChangeLimitContext(ctx, s.recordPath(key), messageRecordLimit, func(current []byte) ([]byte, error) {
					if s.now().UnixMilli() >= accepted.ExpiresUnixMs {
						return nil, errors.New("messages: acceptance expired at canonical publication")
					}
					if current != nil {
						var previous struct {
							Token                    string
							ExpiresUnixMs            int64 `json:"ExpiresAt"`
							Audit                    *messageAuditEntry
							AuditDone                bool
							Start                    *messageStartAttempt
							Delivery                 *messageDeliveryState
							WaitingNoticePostFailure *waitingNoticeFailure
						}
						if err := json.Unmarshal(current, &previous); err != nil || previous.ExpiresUnixMs > now ||
							previous.Audit != nil && !previous.AuditDone || previous.Delivery != nil && !previous.Delivery.Reported ||
							messageStartAuditPending(previous.Audit, previous.Start) ||
							previous.WaitingNoticePostFailure.pending() || s.waitingNoticePosting(key, previous.Token) {
							return nil, errors.New("messages: key publication raced")
						}
					}
					attempted = true
					return json.Marshal(accepted)
				})
				committed = err == nil
				return err
			}
			if question != nil && !accepted.Alias {
				err = s.publishReply(ctx, question, key, token, writeRecord)
			} else {
				err = writeRecord()
			}
			if err != nil {
				return err
			}
			if err := s.retainAcceptedRoute(ctx, key, accepted); err != nil {
				return err
			}
			if err := s.at("acceptance_route_published"); err != nil {
				return err
			}
			return s.at("record_published")
		}
		if accepted.Alias || accepted.Control {
			err = publish()
		} else {
			err = s.publishQueue(ctx, actor, receiver, ref, held && original == nil, launcherTarget, func() error {
				var e error
				loopReplies, e = s.publishWithMessageLoop(ctx, loop, key, token, publish)
				if loopReplies != 0 {
					return errMessageReplyLoop
				}
				return e
			})
		}
		if err != nil {
			return nil, err
		}
		if accepted.Alias {
			p.Pointers = append(p.Pointers[:index], p.Pointers[index+1:]...)
		} else {
			p.Pointers[index].Pending = false
		}
		return json.Marshal(p)
	})
	if errors.Is(err, errMessageChatRetired) {
		return retiredLauncherSendResult(held)
	}
	if errors.Is(err, errMessageReplyLoop) {
		return msg.SendResult{Outcome: msg.OutcomeForbidden, Reason: "loop", LoopReplies: int64(loopReplies)}
	}
	if err != nil {
		return s.refusedAccept("publish", err, unknown)
	}
	visible = true
	receiptErr := s.at("index_published")
	if !accepted.Alias {
		// The message is already visible. Wake its readers even if the
		// sender cannot obtain a definite receipt.
		s.advance()
	}
	if receiptErr != nil {
		return s.refusedAccept("index_published", receiptErr, unknown)
	}
	return messageReceipt(accepted)
}

func (s *messageStore) lookupReceipt(ctx context.Context, actor messageActor, request msg.SendRequest) (msg.SendResult, bool) {
	key, actor, r, err := s.sendRecord(ctx, actor, request.IdempotencyKey)
	if err != nil {
		return s.refusedAccept("receipt_record", err, msg.SendResult{Outcome: msg.OutcomeUnknown}), true
	}
	if r == nil || r.ExpiresUnixMs <= s.now().UnixMilli() {
		return msg.SendResult{}, false
	}
	if !messageSame(r, actor, msg.EncodeSendRequest(&request)) {
		return msg.SendResult{Outcome: msg.OutcomeConflict}, true
	}
	if err := s.retainAcceptedRoute(ctx, key, r); err != nil {
		return s.refusedAccept("receipt_route", err, msg.SendResult{Outcome: msg.OutcomeUnknown}), true
	}
	return messageReceipt(r), true
}
