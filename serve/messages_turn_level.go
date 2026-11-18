package main

import (
	"cmp"
	"context"
	"log"
	"path/filepath"
	"slices"
	"sync"
	"time"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// messageTurnLevels holds the tool level of each chat's woken turn, by chat
// binding: from the wake OA offered
// for the turn until the turn's end signal, a person's turn signal or the
// wake lease, whichever comes first. A read in that time returns the waiting
// messages of that level only. It also keeps the level each offered wake key
// was offered at, which TurnWake takes for the turn the key started.
type messageTurnLevels struct {
	mu     sync.Mutex
	chats  map[string]messageTurnLevel
	keys   map[string]bool
	proofs map[string]messageTurnProof
	// declared, when set, answers for an app's wake declaration whether it
	// limits the host's tools; tests set it for receivers without a Panel
	// manifest.
	declared func(application string) (limitsHostTools, found bool)
}

type messageTurnLevel struct {
	full bool
	// started is a turn that began: OA's wake verb started it or TurnWake
	// named its key. An offer leaves a started turn's level as it is.
	started bool
	until   time.Time
	// owner is the wake key whose start began the turn; empty for an offer
	// or a turn started without one.
	owner string
}

// messageTurnLevelKeys bounds the offered keys kept; past it all start over,
// and TurnWake reads the level of a key it no longer finds from the chat.
const messageTurnLevelKeys = 4096

func (l *messageTurnLevels) keepKeyLocked(key string, full bool) {
	if key == "" {
		return
	}
	if l.keys == nil || len(l.keys) >= messageTurnLevelKeys {
		l.keys = map[string]bool{}
	}
	l.keys[key] = full
}

// setLocked keeps level for binding. Past messageTurnLevelKeys chats it
// first drops the levels whose lease has ended; a live level stays.
// keepKey keeps the level wake key started its turn at, for TurnWake.
func (l *messageTurnLevels) keepKey(key string, full bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.keepKeyLocked(key, full)
}

func (l *messageTurnLevels) setLocked(binding string, level messageTurnLevel, now time.Time) {
	if l.chats == nil {
		l.chats = map[string]messageTurnLevel{}
	}
	if len(l.chats) >= messageTurnLevelKeys {
		for other, kept := range l.chats {
			if !now.Before(kept.until) {
				delete(l.chats, other)
			}
		}
	}
	l.chats[binding] = level
}

// messageTurnOfferLease is how long an offered wake holds its level before
// its turn starts: the helper reserves its ticket, starts the program's turn
// and states the wake. Past it a read is a turn OA did not start, the
// person's own among them.
const messageTurnOfferLease = 2 * time.Minute

// offer records that OA offered wake key at level full to binding's chat.
// The chat's next read is a woken turn's read at that level for
// messageTurnOfferLease, unless a started turn's level is live.
func (l *messageTurnLevels) offer(binding, key string, full bool, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.keepKeyLocked(key, full)
	if current, ok := l.chats[binding]; ok && current.started && now.Before(current.until) {
		return
	}
	l.setLocked(binding, messageTurnLevel{full: full, until: now.Add(messageTurnOfferLease)}, now)
}

// start records that a turn at level full began in binding's chat for the
// wake owner, and keeps key's level; either may be empty.
func (l *messageTurnLevels) start(binding, owner, key string, full bool, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.keepKeyLocked(key, full)
	l.setLocked(binding, messageTurnLevel{full: full, started: true, until: now.Add(messageTurnWakeLease), owner: owner}, now)
}

// keyLevel is the level wake key was offered at, when it is kept.
func (l *messageTurnLevels) keyLevel(key string) (full, found bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	full, found = l.keys[key]
	return full, found
}

// end ends binding's woken turn: its end signal or a person's turn signal.
func (l *messageTurnLevels) end(binding string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.chats, binding)
}

// endOf ends binding's woken turn when the wake owner began it.
func (l *messageTurnLevels) endOf(binding, owner string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if current, ok := l.chats[binding]; ok && current.owner == owner {
		delete(l.chats, binding)
	}
}

// started is the level and lease end of the started turn this runtime holds
// for binding, when its lease is live.
func (l *messageTurnLevels) started(binding string, now time.Time) (full bool, until time.Time, held bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	level, ok := l.chats[binding]
	if !ok || !level.started || !now.Before(level.until) {
		return false, time.Time{}, false
	}
	return level.full, level.until, true
}

// withdraw ends an offer whose wake started no turn; a started turn stays.
func (l *messageTurnLevels) withdraw(binding string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if current, ok := l.chats[binding]; ok && !current.started {
		delete(l.chats, binding)
	}
}

// current is the level this runtime holds for binding's woken turn, or nil,
// and whether that turn started.
func (l *messageTurnLevels) current(binding string, now time.Time) (*bool, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	level, ok := l.chats[binding]
	if !ok {
		return nil, false
	}
	if !now.Before(level.until) {
		delete(l.chats, binding)
		return nil, false
	}
	full := level.full
	return &full, level.started
}

// startWokenTurn records that a woken turn at level full began in actor's
// chat for the wake owner: in memory, and in the chat's wake record, which
// keeps the level and its lease for a runtime that restarts during the turn.
// With cover set, the same edit covers that wake key at that level. Either
// may be empty.
func (s *messageStore) startWokenTurn(ctx context.Context, actor messageActor, owner, cover string, full bool) error {
	now := s.now()
	s.turnLevels.start(messageWakeBinding(actor), owner, cover, full, now)
	return s.recordWokenTurn(ctx, actor.Account, actor.Program, actor.Context, owner, cover, full, now.Add(messageTurnWakeLease))
}

// endWokenTurn ends actor's woken turn, in memory and in the chat's wake
// record: its end signal or a person's turn signal.
func (s *messageStore) endWokenTurn(ctx context.Context, actor messageActor) error {
	s.turnLevels.end(messageWakeBinding(actor))
	return s.clearWokenTurn(ctx, actor.Account, actor.Program, actor.Context, "")
}

// endWokenTurnOf ends actor's woken turn when the wake owner began it, in
// memory and in the chat's wake record. A turn another wake began stays.
func (s *messageStore) endWokenTurnOf(ctx context.Context, actor messageActor, owner string) error {
	s.turnLevels.endOf(messageWakeBinding(actor), owner)
	return s.clearWokenTurn(ctx, actor.Account, actor.Program, actor.Context, owner)
}

// startedTurn is the level and lease end of actor's started woken turn, when
// one runs: the one this runtime holds, else the one the chat's record
// keeps.
func (s *messageStore) startedTurn(ctx context.Context, actor messageActor) (full bool, until time.Time, held bool) {
	now := s.now()
	if full, until, held := s.turnLevels.started(messageWakeBinding(actor), now); held {
		return full, until, true
	}
	if kept := s.chatStartedTurn(ctx, actor.Account, actor.Program, actor.Context, now); kept != nil {
		return kept.Full, time.UnixMilli(kept.Until), true
	}
	return false, time.Time{}, false
}

// wokenLevel is the level of actor's woken turn, or nil when no woken turn
// runs there: a read then returns every level. A started turn this runtime
// holds comes first, then a started turn the chat's record keeps, then an
// offered wake.
func (s *messageStore) wokenLevel(ctx context.Context, actor messageActor) *bool {
	now := s.now()
	level, started := s.turnLevels.current(messageWakeBinding(actor), now)
	if level != nil && started {
		return level
	}
	if kept := s.chatWokenTurn(ctx, actor.Account, actor.Program, actor.Context, now); kept != nil {
		return kept
	}
	return level
}

// holdsReplyOnly reports whether application's chats can run a woken turn
// with their program's own tools held back: its wake declaration says
// limits_host_tools and its image carries this runtime's proof. An app that
// declares no wake runs no integration's woken turn; the gateway limits its
// reply-only turns. Every other chat runs each woken turn with all its tools
// and holds full level only. A proof read is kept for a minute.
func (h *applicationsHost) holdsReplyOnly(ctx context.Context, application string) bool {
	d := h.directory
	if d == nil || h.messages == nil {
		return true
	}
	if declared := h.messages.turnLevels.declared; declared != nil {
		if limits, found := declared(application); found {
			return limits
		}
	}
	if !d.lockRead(ctx) {
		return false
	}
	v, _ := d.keptPanelLocked(application)
	d.mu.RUnlock()
	if v == nil || v.Wake == nil {
		return true
	}
	if !v.Wake.LimitsHostTools {
		return false
	}
	return h.messages.turnLevels.proven(application, panelManifestDigest(v), h.messages.now(), func() bool {
		declared, ok := d.keptIntegrationWake(ctx, application)
		return ok && declared.holdsReplyOnly()
	})
}

// proven is read's answer for application's declaration digest, kept for a
// minute.
func (l *messageTurnLevels) proven(application, digest string, now time.Time, read func() bool) bool {
	l.mu.Lock()
	kept, ok := l.proofs[application]
	l.mu.Unlock()
	if ok && kept.digest == digest && now.Before(kept.until) {
		return kept.proven
	}
	proven := read()
	l.mu.Lock()
	if l.proofs == nil || len(l.proofs) >= messageTurnLevelKeys {
		l.proofs = map[string]messageTurnProof{}
	}
	l.proofs[application] = messageTurnProof{digest: digest, proven: proven, until: now.Add(time.Minute)}
	l.mu.Unlock()
	return proven
}

type messageTurnProof struct {
	digest string
	proven bool
	until  time.Time
}

// chatRunLead is the earliest message waiting in receiving's inbox whose
// level the chat can hold, and that level: a woken turn reads at it. found is false when nothing such waits.
// wake is the caller's one read of the receiver's wake declaration.
func (h *applicationsHost) chatRunLead(ctx context.Context, receiving messageActor, receiverProgram string, holdsReply bool, wake receiverWake) (key string, lead *messageRecord, full, found bool, err error) {
	refs, err := h.messages.queueCandidates(ctx, receiving.Account, receiving.Program, receiving.Context)
	if err != nil {
		return "", nil, false, false, err
	}
	now := h.messages.now().UnixMilli()
	for _, ref := range refs {
		if ref.DeliveryReport != "" || ref.EventVersion > 0 {
			continue
		}
		r, err := h.messages.readRecord(ctx, ref.Key)
		if err != nil {
			return "", nil, false, false, err
		}
		if r == nil || r.Token != ref.Token || r.ExpiresUnixMs <= now || r.Acked || r.Refused || r.Alias || r.Control {
			continue
		}
		state, err := h.messages.currentState(ctx, ref.Key, r)
		if err != nil {
			return "", nil, false, false, err
		}
		if state.Refused || state.Held {
			continue
		}
		level := h.messageToolLevel(ctx, r, receiving.Account, receiving.Application, receiverProgram, wake)
		if !level && !holdsReply {
			continue
		}
		return ref.Key, r, level, true, nil
	}
	return "", nil, false, false, nil
}

// wokenTurnLevel is the level of the turn wake started in actor's chat: the
// level the key was offered at, else the chat's current woken level, else the
// level of the chat's earliest waiting message it can hold. A chat that
// cannot hold reply-only runs every woken turn at full level, and its read
// returns full-level messages only.
func (h *applicationsHost) wokenTurnLevel(ctx context.Context, actor messageActor, wake string) bool {
	holdsReply := h.holdsReplyOnly(ctx, actor.Application)
	if !holdsReply {
		return true
	}
	if full, found := h.messages.turnLevels.keyLevel(wake); found {
		return full
	}
	if current := h.messages.wokenLevel(ctx, actor); current != nil {
		return *current
	}
	_, _, full, found, err := h.chatRunLead(ctx, actor, actor.Program, holdsReply, h.directory.readReceiverWake(ctx, actor.Application))
	if err != nil || !found {
		// Nothing readable waits: a reply-only turn holds the least.
		return false
	}
	return full
}

// messageWakeCandidate is a waiting message a woken turn may read: its wake
// key, acceptance time and level, and whether its sender waits for it.
type messageWakeCandidate struct {
	key     string
	at      int64
	full    bool
	awaited bool
}

// messageUnheldWake is a reply-only message in a chat that keeps its own
// tools: it starts no turn. key is its wake key, message its record key.
type messageUnheldWake struct {
	key     string
	message string
	record  *messageRecord
}

// messageWakeLevel chooses the level of the chat's next woken turn, the
// level of the earliest candidate, and the wake keys offered for it: the
// candidates of that level and the notices its key does not cover. With no
// candidate the level is full.
func messageWakeLevel(candidates []messageWakeCandidate, reportKeys []string, wokenFull, wokenReply string) (full bool, keys []string, awaited int64) {
	full = true
	if len(candidates) > 0 {
		earliest := slices.MinFunc(candidates, func(a, b messageWakeCandidate) int {
			if a.at != b.at {
				return cmp.Compare(a.at, b.at)
			}
			return cmp.Compare(a.key, b.key)
		})
		full = earliest.full
	}
	for _, c := range candidates {
		if c.full == full {
			keys = append(keys, c.key)
			if c.awaited {
				awaited++
			}
		}
	}
	covered := wokenReply
	if full {
		covered = wokenFull
	}
	for _, key := range reportKeys {
		if key > covered {
			keys = append(keys, key)
		}
	}
	return full, keys, awaited
}

// askUnheldWakes raises or joins the full-tools question once for each local
// sender whose reply-only messages wait in actor's chat, at the moment they
// would have started a turn. A paired
// computer's sender is asked nothing. The chat's record covers them at
// reply-only level, so each is asked about once. Each message reads the start state
// work_not_allowed, which Activity shows.
func (h *applicationsHost) askUnheldWakes(ctx context.Context, actor messageActor, unheld []messageUnheldWake) {
	if len(unheld) == 0 {
		return
	}
	h.openWorkNotAllowed(ctx, actor, unheld)
	newest := ""
	asked := map[string]bool{}
	for _, w := range unheld {
		newest = max(newest, w.key)
		chat := w.record.Actor.Application + "\x00" + w.record.Actor.fullToolsChat()
		if w.record.Actor.Remote != nil || asked[chat] {
			continue
		}
		asked[chat] = true
		h.askFullToolsFor(ctx, w.record, actor, actor.Program)
	}
	if err := h.messages.recordChatWake(ctx, actor.Account, actor.Program, actor.Context, newest, false); err != nil && h.report != nil {
		h.report(err)
	}
}

// offerNextRun starts the next turn of a chat whose woken turn has ended
// with messages still waiting that it can hold. A turn that read its run leaves a new earliest
// message, whose start is offered again at once, at its own level; a turn
// that read nothing leaves the same one, whose start keeps the tries and
// gaps it has.
func (h *applicationsHost) offerNextRun(receiving messageActor, application, receiverProgram string, holdsReply bool, previous string, wake receiverWake) {
	if h.ctx == nil || h.messages == nil {
		return
	}
	leadKey, lead, _, found, err := h.chatRunLead(h.ctx, receiving, receiverProgram, holdsReply, wake)
	if err != nil {
		log.Printf("messages: the next turn of %s chat %s did not read: %v", application, receiving.Context, err)
		return
	}
	if !found || leadKey == previous {
		return
	}
	if lead.Start != nil && lead.Start.State != "" {
		if err := h.settleMessageStart(h.ctx, leadKey, lead, func(start *messageStartAttempt) {
			start.State, start.Reason, start.HostPID, start.HostStarted = "unknown", "", 0, 0
			start.Again = h.messages.now().UnixMilli()
		}); err != nil {
			log.Printf("messages: the next turn of %s chat %s was not offered: %v", application, receiving.Context, err)
			return
		}
	}
	log.Printf("messages: %s chat %s has messages waiting after its turn; message %s starts the next turn", application, receiving.Context, leadKey)
	h.messages.progress.publish(false, false, messageExpiryIdentity{leadKey, lead.Token})
}

// workNotAllowed is work_not_allowed for sender's messages to receiving's
// chat, or nil: the chat's integration runs every woken turn with all its
// program's tools, and sender's messages read there at reply-only level, so
// they start no turn and wait for the chat's next turn OA did not start or
// for the person's Allow. Display
// data; it grants nothing.
func (h *applicationsHost) workNotAllowed(ctx context.Context, sender, receiving messageActor) *msg.WakeBlocked {
	if h.directory == nil || h.holdsReplyOnly(ctx, receiving.Application) {
		return nil
	}
	if h.messageToolLevel(ctx, &messageRecord{Actor: sender}, receiving.Account, receiving.Application, receiving.Program, h.directory.readReceiverWake(ctx, receiving.Application)) {
		return nil
	}
	blocked := msg.WakeBlockedWorkNotAllowed
	return &blocked
}

// messageLevelMemo reads each sender's level once per snapshot: every
// message of one sender chat reads at the same level, and every sender
// against one read of the receiver's wake declaration.
type messageLevelMemo struct {
	levels map[string]bool
	wake   *receiverWake
}

func (m *messageLevelMemo) of(ctx context.Context, h *applicationsHost, r *messageRecord, receiving messageActor) bool {
	sender := "local\x00" + r.Actor.Application + "\x00" + r.Actor.fullToolsChat()
	if r.Actor.Remote != nil {
		sender = "remote\x00" + r.Actor.Remote.PeerKey + "\x00" + r.Actor.Application
	}
	if full, known := m.levels[sender]; known {
		return full
	}
	if m.wake == nil {
		wake := h.directory.readReceiverWake(ctx, receiving.Application)
		m.wake = &wake
	}
	full := h.messageToolLevel(ctx, r, receiving.Account, receiving.Application, receiving.Program, *m.wake)
	if m.levels == nil {
		m.levels = map[string]bool{}
	}
	m.levels[sender] = full
	return full
}

// messageTurnWaitKey names the messages whose start waits behind actor's
// started woken turn.
func messageTurnWaitKey(actor messageActor) string {
	return "turn\x00" + messageWakeBinding(actor)
}

// endChatTurn ends actor's woken turn on its end signal or a person's turn
// signal. The messages whose start waited behind it are due at once.
func (h *applicationsHost) endChatTurn(ctx context.Context, actor messageActor) error {
	err := h.messages.endWokenTurn(ctx, actor)
	h.releaseTurnWaiters(ctx, actor)
	return err
}

// releaseTurnWaiters hands the messages that waited behind actor's started
// woken turn back to the progress loop, each start due now.
func (h *applicationsHost) releaseTurnWaiters(ctx context.Context, actor messageActor) {
	chat := messageTurnWaitKey(actor)
	h.chatWaitersMu.Lock()
	waiting := h.chatWaiters[chat]
	delete(h.chatWaiters, chat)
	h.chatWaitersMu.Unlock()
	if len(waiting) == 0 || h.messages == nil {
		return
	}
	now := h.messages.now().UnixMilli()
	ids := make([]messageExpiryIdentity, 0, len(waiting))
	for id := range waiting {
		ids = append(ids, id)
		if err := h.messages.updateMessageNotice(ctx, id.key, id.token, func(current *messageRecord) {
			if current.Start != nil && current.Start.State == "unknown" && current.Start.Again > now {
				current.Start.Again = now
			}
		}); err != nil {
			log.Printf("messages: message %s waits for its next try after the turn it waited for ended: %v", id.key, err)
		}
	}
	h.messages.progress.publish(false, false, ids...)
}

// recordWorkNotAllowed gives a message that waits under work_not_allowed that
// start state, with the start permit resource and the chat's folder, and
// writes its Activity row. With positioned, the deciding pass has made all
// its rights reads, and the record keeps the rules' position read now. A
// message with a start state keeps it.
func (h *applicationsHost) recordWorkNotAllowed(ctx context.Context, key string, r *messageRecord, resource, folder string, positioned bool) error {
	attempt := &messageStartAttempt{Resource: resource, Attempt: messageStartAttemptID(key, r.Token), At: h.messages.now().UnixMilli(), Folder: folder, State: messageStartWorkNotAllowed}
	if positioned {
		if at, known := h.messageRulesPosition(ctx); known {
			attempt.RulesAt = &at
		}
	}
	if err := h.messages.updateMessageNotice(ctx, key, r.Token, func(current *messageRecord) {
		if current.Start == nil {
			current.Start = attempt
		}
	}); err != nil {
		return err
	}
	current, err := h.messages.readRecord(ctx, key)
	if err != nil || current == nil {
		return err
	}
	return h.flushMessageStartAudit(ctx, key, current)
}

// openWorkNotAllowed records work_not_allowed for the messages that wait in
// actor's open chat because no woken turn there can hold them. Activity
// shows it as the closed path's start state.
func (h *applicationsHost) openWorkNotAllowed(ctx context.Context, actor messageActor, unheld []messageUnheldWake) {
	folder := ""
	if chat, err := h.messages.wakeChat(ctx, actor.Account, actor.Program, actor.Context); err == nil && chat.Launch != nil && chat.Launch.Cwd != "" {
		folder = filepath.Base(chat.Launch.Cwd)
	}
	for _, w := range unheld {
		if w.record.Start != nil {
			continue
		}
		resource := messageStartResource(actor.Application)
		if p := w.record.Actor.Remote; p != nil {
			resource = messagePairedStartResource(p.PeerKey, p.Generation, actor.Application)
		}
		if w.message == "" {
			continue
		}
		if err := h.recordWorkNotAllowed(ctx, w.message, w.record, resource, folder, false); err != nil {
			log.Printf("messages: message %s waits in %s chat %s; its Activity row was not written: %v", w.message, actor.Application, actor.Context, err)
		}
	}
}
