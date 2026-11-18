package main

import (
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	cas "github.com/openabstractions/abstraction-cas/go"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// AB-1s architect ruling 2026-11-09, open-chat wake chains. An open chat's
// wake is a key serve projected on that inbox's own headers. When the gateway
// confirms that a turn consumed the key's pointer, it states the key through
// TurnWake; every message the inbox sends while that row lives carries the
// chain of the message the key was projected for, and the existing hop limit
// stops two open chats from waking each other forever. A person's turn or the
// turn's end clears the row with an empty key.

// messageWakeIndexed bounds the in-memory key index; past it, expired rows go
// first and then the whole index, which the durable order files back.
const messageWakeIndexed = 4096

var errMessageWakeFuture = errors.New("messages: wake key past the durable sequence")

type messageWakeTarget struct {
	key, token string
	expires    int64
	// An undelivered report's key carries the chain its notice recorded.
	notice, chained bool
	chain           []string
}

// parseMessageWakeKey splits a projected key into its binding and order, the
// shape wakeForRecord writes: 64 hex digits, a hyphen and 20 decimal digits.
func parseMessageWakeKey(wake string) (string, uint64, bool) {
	binding, digits, ok := strings.Cut(wake, "-")
	if !ok || !agentHex(binding, 32) || len(digits) != 20 {
		return "", 0, false
	}
	for _, c := range digits {
		if c < '0' || c > '9' {
			return "", 0, false
		}
	}
	order, err := strconv.ParseUint(digits, 10, 64)
	if err != nil || order == 0 {
		return "", 0, false
	}
	return binding, order, true
}

func (s *messageStore) indexWake(wake string, target messageWakeTarget) {
	s.wakeMu.Lock()
	defer s.wakeMu.Unlock()
	if s.wakeIndex == nil {
		s.wakeIndex = map[string]messageWakeTarget{}
	}
	if _, ok := s.wakeIndex[wake]; !ok && len(s.wakeIndex) >= messageWakeIndexed {
		now := s.now().UnixMilli()
		for k, v := range s.wakeIndex {
			if v.expires <= now {
				delete(s.wakeIndex, k)
			}
		}
		if len(s.wakeIndex) >= messageWakeIndexed {
			clear(s.wakeIndex)
		}
	}
	s.wakeIndex[wake] = target
}

func (s *messageStore) indexedWake(wake string) (messageWakeTarget, bool) {
	s.wakeMu.Lock()
	defer s.wakeMu.Unlock()
	target, ok := s.wakeIndex[wake]
	return target, ok
}

// scanWakeOrder finds the retained record whose durable wake order file holds
// this binding and order.
func (s *messageStore) scanWakeOrder(ctx context.Context, binding string, order uint64) (messageWakeTarget, bool, error) {
	entries, err := os.ReadDir(filepath.Join(s.dir, "states"))
	if err != nil {
		return messageWakeTarget{}, false, err
	}
	for _, entry := range entries {
		if name, ok := strings.CutSuffix(entry.Name(), "-notice.json"); ok {
			name, released := strings.CutSuffix(name, "-released")
			key, token, ok := strings.Cut(name, "-")
			if !ok || !messageTargetValid(key, token) || key == "" {
				continue
			}
			path := s.noticePath(key, token)
			if released {
				path = s.noticeOrderPath(messageEventRef{Key: key, Token: token, Change: messageReleaseChange(token)})
			}
			raw, err := cas.ReadLimitContext(ctx, path, messageNoticeLimit)
			if err != nil || raw == nil {
				continue
			}
			n, err := readMessageNoticeWake(raw)
			if err != nil || n.Binding != binding || n.Order != order {
				continue
			}
			if released {
				// The chain lives with the message's delivery notice.
				if raw, err := cas.ReadLimitContext(ctx, s.noticePath(key, token), messageNoticeLimit); err == nil && raw != nil {
					if chained, err := readMessageNoticeWake(raw); err == nil {
						n.Chain, n.Chained = chained.Chain, chained.Chained
					}
				}
			}
			return messageWakeTarget{key: key, token: token, notice: true, chain: n.Chain, chained: n.Chained}, true, nil
		}
		name, ok := strings.CutSuffix(entry.Name(), "-wake.json")
		if !ok {
			continue
		}
		key, token, ok := strings.Cut(name, "-")
		if !ok || !messageTargetValid(key, token) || key == "" {
			continue
		}
		raw, err := cas.ReadLimitContext(ctx, s.wakeOrderPath(key, token), 1024)
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, cas.ErrNoValue) || raw == nil && err == nil {
			continue
		}
		if err != nil {
			return messageWakeTarget{}, false, err
		}
		var stored messageWakeOrder
		if messageStoredJSON(raw, &stored) != nil || stored.Binding != binding || stored.Order != order {
			continue
		}
		return messageWakeTarget{key: key, token: token}, true, nil
	}
	return messageWakeTarget{}, false, nil
}

// wakeChainFor is the chain a turn woken by this own-binding key carries: the
// chain of the record the key was projected for plus that record's ID. A key
// past the durable sequence was never projected. A key whose record is gone
// sets a chain at the hop limit, so the turn wakes nobody.
func (s *messageStore) wakeChainFor(ctx context.Context, wake, binding string, order uint64) ([]string, error) {
	raw, err := cas.ReadLimitContext(ctx, s.ownerPath(), 4096)
	if err != nil {
		return nil, err
	}
	owner, err := readMessageStoreOwner(raw)
	if err != nil {
		return nil, err
	}
	if owner.Nonce != s.ownerNonce {
		return nil, errors.New("messages: store owner changed")
	}
	if order > *owner.Next {
		return nil, errMessageWakeFuture
	}
	target, found := s.indexedWake(wake)
	if !found {
		if target, found, err = s.scanWakeOrder(ctx, binding, order); err != nil {
			return nil, err
		}
	}
	if found && target.notice {
		// An undelivered report's turn carries the sending turn's chain; a
		// notice without one carries the hop limit.
		if !target.chained {
			return messageWakeLimitChain(wake), nil
		}
		return slices.Clone(target.chain), nil
	}
	if found {
		r, err := s.readRecord(ctx, target.key)
		if err != nil {
			return nil, err
		}
		if r != nil && r.Token == target.token && r.ExpiresUnixMs > s.now().UnixMilli() {
			s.indexWake(wake, messageWakeTarget{key: target.key, token: r.Token, expires: r.ExpiresUnixMs})
			chain := messageWakeChain(r)
			if len(chain) > messageWakeHopLimit {
				chain = chain[len(chain)-messageWakeHopLimit:]
			}
			return chain, nil
		}
	}
	return messageWakeLimitChain(wake), nil
}

// messageWakeLimitChain is a stored chain already at the hop limit for a wake
// whose message is no longer retained. Activity shows the key it came from.
func messageWakeLimitChain(wake string) []string {
	return slices.Repeat([]string{"wake:" + wake}, messageWakeHopLimit)
}

// TurnWake records which projected wake started the caller's current turn, or
// ends that turn's chain with an empty key. A key also records the wake in
// the chat's record. Admission is Send's: the retained
// native owner of instance and source_context. A key must carry the caller's
// own wake binding, so a peer can neither set nor clear another inbox's chain.
func (r *messagesReceiver) TurnWake(instance, sourceContext, wake string) (msg.TurnWakeResult, error) {
	return r.TurnWakeWithBlocked(instance, sourceContext, wake, nil)
}

// TurnWakeWithBlocked is TurnWake with the owner's statement that its
// program could not start a turn. The runtime records blocked for the
// caller's own inbox as it records its own wake verb's answer; a nonempty
// wake clears it, because a turn started.
func (r *messagesReceiver) TurnWakeWithBlocked(instance, sourceContext, wake string, blocked *msg.WakeBlocked) (msg.TurnWakeResult, error) {
	result := func(outcome msg.Outcome) (msg.TurnWakeResult, error) {
		return msg.TurnWakeResult{Outcome: outcome}, nil
	}
	if r.remote != nil || r.call == nil || r.selectedPeer != "" {
		return result(msg.OutcomeForbidden)
	}
	if r.host == nil || r.host.messages == nil || r.host.directory == nil {
		return result(msg.OutcomeUnavailable)
	}
	var binding string
	var order uint64
	if wake != "" {
		var ok bool
		if binding, order, ok = parseMessageWakeKey(wake); !ok {
			return result(msg.OutcomeInvalid)
		}
	}
	actor, _, _, process, ok := r.ownerProcess(instance, sourceContext)
	if !ok {
		return result(msg.OutcomeForbidden)
	}
	d := r.host.directory
	if blocked != nil && *blocked != "" {
		if err := r.host.messages.recordChatWakeBlockedReason(r.ctx, actor.Account, actor.Program, actor.Context, *blocked); err != nil {
			r.reportMessageError("turn wake blocked", err)
			return result(msg.OutcomeUnavailable)
		}
		if wake == "" {
			// A wake that started no turn leaves the running turn's chain.
			return result(msg.OutcomePage)
		}
	}
	if wake == "" {
		d.messageWakes.endTurn(actor.Application, actor.Context)
		return result(msg.OutcomePage)
	}
	if binding != messageWakeBinding(actor) {
		return result(msg.OutcomeForbidden)
	}
	chain, err := r.host.messages.wakeChainFor(r.ctx, wake, binding, order)
	if errors.Is(err, errMessageWakeFuture) {
		return result(msg.OutcomeInvalid)
	}
	if err != nil {
		r.reportMessageError("turn wake", err)
		return result(msg.OutcomeUnavailable)
	}
	d.messageWakes.turn(actor.Application, actor.Context, chain, d.now())
	cursor := r.host.messages.answeredCursor(r.ctx, actor.Account, actor.Program, actor.Context, process)
	r.host.declareWokenTurnOwner(wake, wokenTurnOwner{actor: actor, process: process, cursor: cursor})
	if err := r.host.messages.recordChatWakeBlocked(r.ctx, actor.Account, actor.Program, actor.Context, false); err != nil {
		r.reportMessageError("turn wake blocked clear", err)
	}
	// The chat's record covers this wake: its headers offer no wake again
	// until a newer message.
	if err := r.host.messages.recordChatWake(r.ctx, actor.Account, actor.Program, actor.Context, wake); err != nil {
		r.reportMessageError("turn wake record", err)
	}
	return result(msg.OutcomePage)
}

// PersonTurn resets only the exact chat admitted by the retained native inbox.
func (r *messagesReceiver) PersonTurn(instance, sourceContext string) (msg.TurnWakeResult, error) {
	if r.remote != nil || r.call == nil || r.selectedPeer != "" {
		return msg.TurnWakeResult{Outcome: msg.OutcomeForbidden}, nil
	}
	if r.host == nil || r.host.messages == nil || r.host.directory == nil {
		return msg.TurnWakeResult{Outcome: msg.OutcomeUnavailable}, nil
	}
	actor, _, _, ok := r.owner(instance, sourceContext)
	if !ok {
		return msg.TurnWakeResult{Outcome: msg.OutcomeForbidden}, nil
	}
	if err := r.host.messages.resetMessageLoopsForChat(r.ctx, actor.Account, actor.Program, actor.Context); err != nil {
		r.reportMessageError("person turn", err)
		return msg.TurnWakeResult{Outcome: msg.OutcomeUnavailable}, nil
	}
	// A person's turn shows the program runs turns again.
	if blocked := r.host.messages.chatWakeBlocked(r.ctx, actor.Account, actor.Program, actor.Context); blocked != nil && *blocked == msg.WakeBlockedWakeFailed || blocked != nil && *blocked == msg.WakeBlockedWakeUnsupported {
		if err := r.host.messages.recordChatWakeBlocked(r.ctx, actor.Account, actor.Program, actor.Context, false); err != nil {
			r.reportMessageError("person turn blocked clear", err)
		}
	}
	return msg.TurnWakeResult{Outcome: msg.OutcomePage}, nil
}

// wokenTurnOwner is the inbox owner that declared TurnWake with a wake key:
// its inbox, its receiving process and the cursor of the live page answered
// to that process when it declared. conflict marks a key that two different
// processes declared; its turn commits no page.
type wokenTurnOwner struct {
	actor    messageActor
	process  string
	cursor   string
	conflict bool
}

// sameDeclarer reports whether o and other name one inbox and one process.
func (o wokenTurnOwner) sameDeclarer(other wokenTurnOwner) bool {
	return o.process == other.process && o.actor.Account == other.actor.Account && o.actor.Program == other.actor.Program && o.actor.Context == other.actor.Context
}

// declareWokenTurnOwner records owner as the declarer of wake while the
// start of that wake runs. The first declaration names the owner; a
// declaration by the same inbox and process replaces the cursor; a
// declaration by a different process turns the key into a conflict, so the
// end of the turn commits nothing and the page is offered again.
func (h *applicationsHost) declareWokenTurnOwner(wake string, owner wokenTurnOwner) {
	for {
		value, ok := h.wokenTurnOwners.Load(wake)
		if !ok {
			return
		}
		current, _ := value.(wokenTurnOwner)
		next := owner
		switch {
		case current.conflict || current == owner:
			return
		case current.process != "" && current.sameDeclarer(owner):
		case current.process != "":
			next = wokenTurnOwner{conflict: true}
			log.Printf("messages: wake %s was declared by two processes; its turn reads no page", wake)
		}
		if h.wokenTurnOwners.CompareAndSwap(wake, current, next) {
			return
		}
	}
}

// finishWokenTurn waits, through turnEnd, for the end of the turn an
// integration wake with key wake started, until the runtime stops or the
// message expires. When the turn ended with success and the inbox owner that
// declared TurnWake with wake still holds the live page its last
// declaration covered, that page is committed as its owner's next Wait
// would commit it. Any other page waits for the next Wait.
func (h *applicationsHost) finishWokenTurn(turnEnd func(context.Context) bool, wake string, expires int64) {
	base := h.ctx
	if base == nil {
		return
	}
	wait, cancel := context.WithDeadline(base, time.UnixMilli(expires))
	succeeded := turnEnd(wait)
	cancel()
	if !succeeded {
		return
	}
	value, _ := h.wokenTurnOwners.Load(wake)
	owner, _ := value.(wokenTurnOwner)
	if owner.conflict {
		log.Printf("messages: woken turn for %s ended well, and two processes declared it; its page is offered again", wake)
		return
	}
	if owner.process == "" {
		log.Printf("messages: woken turn for %s ended well, and no inbox declared it; its page waits for the next Wait", wake)
		return
	}
	if owner.cursor == "" {
		log.Printf("messages: woken turn for %s ended well, and its declaration covered no page; its page waits for the next Wait", wake)
		return
	}
	committed, err := h.messages.commitTurnPage(base, owner.actor.Account, owner.actor.Program, owner.actor.Context, owner.process, owner.cursor)
	switch {
	case err != nil:
		log.Printf("messages: woken turn page for %s not committed: %v", wake, err)
	case committed:
		log.Printf("messages: woken turn for %s ended well; its page is read", wake)
	default:
		log.Printf("messages: woken turn for %s ended well, and its process holds a page it was not shown; that page waits for the next Wait", wake)
	}
}
