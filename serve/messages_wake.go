package main

import (
	"context"
	"errors"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/wakeblocked"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
)

// VISION 2026-10-31 design conditions: Activity records the origin chain, and
// a turn woken by a peer cannot wake another session without its own question,
// within a hop limit.
//
// A woken turn's messages leave through the receiver server OA started for it,
// bound to the woken inbox context. While that start runs, every message sent
// from that application and context carries the chain of question IDs that
// woke it: the waking question's own chain plus that question. A message whose
// chain already holds messageWakeHopLimit IDs never starts a receiver and
// projects no wake for an open idle chat; it waits for the receiver's next read.
//
// Two woken turns in a row: a person's turn may wake a second assistant, whose
// turn may wake a third; the third's questions start nothing. A longer chain is
// a loop or a runaway more often than a task the person asked for, and each
// step that starts an agent costs one start from the person's hourly start setting.
const messageWakeHopLimit = wakeblocked.WakeHopLimit

type messageOriginKey struct{}

func withMessageOrigin(ctx context.Context, origin []string) context.Context {
	if len(origin) == 0 {
		return ctx
	}
	return context.WithValue(ctx, messageOriginKey{}, slices.Clone(origin))
}

func messageOriginFrom(ctx context.Context) []string {
	origin, _ := ctx.Value(messageOriginKey{}).([]string)
	return slices.Clone(origin)
}

// validMessageOrigin bounds a stored chain: at most the hop limit, each a
// message ID of the canonical record's shape.
func validMessageOrigin(origin []string) bool {
	if len(origin) > messageWakeHopLimit {
		return false
	}
	for _, id := range origin {
		if id == "" || len(id) > 128 || strings.ContainsRune(id, ',') || strings.IndexFunc(id, unicode.IsControl) >= 0 {
			return false
		}
	}
	return true
}

// messageChainWakes reports whether this message may wake its receiver: its
// chain holds fewer than messageWakeHopLimit woken turns. One bound governs a
// dormant receiver's start and an open idle chat's wake pointer, for every
// kind that wakes. A message past it waits for the receiver's next read.
func messageChainWakes(r *messageRecord) bool {
	return len(r.Origin) < messageWakeHopLimit
}

// messageWakeChain is the chain a turn woken by this question carries.
func messageWakeChain(r *messageRecord) []string {
	return append(slices.Clone(r.Origin), r.ID)
}

// messageTurnWakeLease ends an open chat's turn row this long after its last
// TurnWake key, the gateway's wake ticket lease, when no turn signal arrives.
const messageTurnWakeLease = 30 * time.Minute

// A row is either a serve-run start (attempt set), which ends with its start,
// or an open chat's woken turn (until set), which TurnWake records and ends.
type messageWake struct {
	attempt string
	origin  []string
	until   time.Time
}

type messageWakes struct {
	mu   sync.Mutex
	rows map[string]messageWake
}

// turn records the chain of the wake that started an open chat's current
// turn. A live row keeps the longer chain and its lease restarts. Inside a
// serve-run start the start's row stays and keeps the longer chain.
func (w *messageWakes) turn(application, contextName string, origin []string, now time.Time) {
	key := application + "\x00" + contextName
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.rows == nil {
		w.rows = map[string]messageWake{}
	}
	row, ok := w.rows[key]
	if ok && row.attempt != "" {
		if len(origin) > len(row.origin) {
			row.origin = slices.Clone(origin)
			w.rows[key] = row
		}
		return
	}
	if ok && now.Before(row.until) && len(row.origin) > len(origin) {
		origin = row.origin
	}
	w.rows[key] = messageWake{origin: slices.Clone(origin), until: now.Add(messageTurnWakeLease)}
}

// holdTurn records an open chat's turn that lasts until its end signal, and
// one wake lease at most when that signal never comes.
func (w *messageWakes) holdTurn(application, contextName string, origin []string, now time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.rows == nil {
		w.rows = map[string]messageWake{}
	}
	w.rows[application+"\x00"+contextName] = messageWake{origin: slices.Clone(origin), until: now.Add(messageTurnWakeLease)}
}

// endTurn ends an open chat's turn row. A serve-run start's row ends only with
// its start.
func (w *messageWakes) endTurn(application, contextName string) {
	key := application + "\x00" + contextName
	w.mu.Lock()
	defer w.mu.Unlock()
	if row, ok := w.rows[key]; ok && row.attempt == "" {
		delete(w.rows, key)
	}
}

// begin records a running woken turn for its application and inbox context
// and returns its end. A later start for the same context replaces it; the
// earlier end then leaves the later one in place.
func (w *messageWakes) begin(application, contextName, attempt string, origin []string) func() {
	key := application + "\x00" + contextName
	w.mu.Lock()
	if w.rows == nil {
		w.rows = map[string]messageWake{}
	}
	w.rows[key] = messageWake{attempt: attempt, origin: slices.Clone(origin)}
	w.mu.Unlock()
	return func() {
		w.mu.Lock()
		if w.rows[key].attempt == attempt {
			delete(w.rows, key)
		}
		w.mu.Unlock()
	}
}

// origin is the chain a message sent now from this application and context
// carries; empty when no woken turn runs there.
func (w *messageWakes) origin(application, contextName string, now time.Time) []string {
	key := application + "\x00" + contextName
	w.mu.Lock()
	defer w.mu.Unlock()
	row, ok := w.rows[key]
	if ok && row.attempt == "" && !now.Before(row.until) {
		delete(w.rows, key)
		return nil
	}
	return slices.Clone(row.origin)
}

// woken reports whether the chat runs a turn another message woke.
func (w *messageWakes) woken(application, contextName string, now time.Time) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	row, ok := w.rows[application+"\x00"+contextName]
	return ok && (row.attempt != "" || now.Before(row.until))

}

// personTurns holds, per application and inbox context, the inbox instance
// whose retained native owner reported that the person started the chat's
// current turn. The next TurnWake for that chat ends it; a later inbox of the
// chat has another instance and holds no person start.
type personTurns struct {
	mu   sync.Mutex
	rows map[string]string
}

func (p *personTurns) start(application, contextName, instance string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.rows == nil {
		p.rows = map[string]string{}
	}
	p.rows[application+"\x00"+contextName] = instance
}

func (p *personTurns) end(application, contextName string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.rows, application+"\x00"+contextName)
}

// endInstance removes the chat's row when instance holds it: its inbox
// closed.
func (p *personTurns) endInstance(application, contextName, instance string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	key := application + "\x00" + contextName
	if got, ok := p.rows[key]; ok && got == instance {
		delete(p.rows, key)
	}
}

// running reports whether a person's start holds the chat's current turn.
func (p *personTurns) running(application, contextName string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, ok := p.rows[application+"\x00"+contextName]
	return ok
}

// held reports whether the chat's inbox instance reported a person's start
// for its current turn.
func (p *personTurns) held(application, contextName, instance string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	got, ok := p.rows[application+"\x00"+contextName]
	return ok && instance != "" && got == instance
}

// messageStartTurn identifies a claimed attempt and its exact message record.
// The expiry is fixed by that record.
type messageStartTurn struct {
	message, attempt string
	expiresUnixMs    int64
}

// A wokenTurn is one running woken turn: its continue check and the cancel
// of its lifetime. done closes once the turn's session has closed, and
// settled once the recheck that refused it has settled its launch. Guarded
// by the launcher's lock: launch is the tree its launcher runs in once
// started, with the turn's hold on it; ended is set once a check refused the
// turn, after which that recheck settles the launch; and abandoned once that
// settlement ran out of time before the launch was attached.
type wokenTurn struct {
	id        messageStartTurn
	check     func(context.Context) error
	cancel    context.CancelFunc
	done      chan struct{}
	settled   chan struct{}
	settleErr error // read after settled closes
	launch    *ownedLaunch
	ended     bool
	abandoned bool
}

// holdTurn records a running woken turn for recheckTurns and returns it with
// its release, which the turn calls once its session has closed. A turn that
// ended normally drops its hold on the launch there; the recheck that
// refused a turn drops that turn's hold.
func (b *ownedMessageStarts) holdTurn(id messageStartTurn, check func(context.Context) error, cancel context.CancelFunc) (*wokenTurn, func()) {
	turn := &wokenTurn{id: id, check: check, cancel: cancel, done: make(chan struct{}), settled: make(chan struct{})}
	b.mu.Lock()
	b.pruneTurnExitFailuresLocked()
	if b.turns == nil {
		b.turns = map[*wokenTurn]struct{}{}
	}
	b.turns[turn] = struct{}{}
	b.mu.Unlock()
	return turn, func() {
		b.mu.Lock()
		var launch *ownedLaunch
		if !turn.ended {
			delete(b.turns, turn)
			launch, turn.launch = turn.launch, nil
		}
		b.mu.Unlock()
		launch.drop()
		b.mu.Lock()
		close(turn.done)
		select {
		case <-turn.settled:
			delete(b.turns, turn)
		default:
		}
		b.mu.Unlock()
	}
}

// attachLaunch gives turn a hold on the tree its launcher runs in. A turn
// whose settlement already ran out of time has its launch stopped at once.
func (b *ownedMessageStarts) attachLaunch(turn *wokenTurn, launch *ownedLaunch) {
	if turn == nil || !launch.keep() {
		return
	}
	b.mu.Lock()
	abandoned := turn.abandoned
	if !abandoned {
		turn.launch = launch
	}
	b.mu.Unlock()
	if abandoned {
		//unchecked: the refused turn's launch is ended; its stop is reported where it was abandoned
		_ = launch.stop()
		launch.drop()
	}
}

// recheckTurns decides every running woken turn again and cancels each one
// its check refuses: the person's stop or a withdrawn or expired start
// permit. It returns once every refused turn's session has closed and its
// launch, the launcher and every process it started, has exited, so a
// revoke or a stop answers after the turn has ended (rights RIGHTS-R23). A
// turn another recheck refused first is waited for until that recheck has
// settled it. A launch still running when ctx ends is stopped through its
// job, and the recheck returns once it has exited. When ctx ends before a
// refused turn's session has closed, its launch is stopped and ctx's error
// returns.
func (b *ownedMessageStarts) recheckTurns(ctx context.Context) error {
	return b.settleTurns(ctx, messageStartTurn{})
}

// stopTurn consumes a Stop already committed for this exact attempt. A later
// failing record read cannot undo that decision. A future hold for the same
// attempt must still pass the canonical start guard before it can launch.
func (b *ownedMessageStarts) stopTurn(ctx context.Context, id messageStartTurn) error {
	if id.message == "" || id.attempt == "" {
		return errors.New("messages: stopped turn identity unavailable")
	}
	return b.settleTurns(ctx, id)
}

func (b *ownedMessageStarts) settleTurns(ctx context.Context, target messageStartTurn) error {
	if b == nil {
		return nil
	}
	exact := target != (messageStartTurn{})
	b.mu.Lock()
	priorFailure := b.turnExitFailures[target]
	now := b.pruneTurnExitFailuresLocked()
	turns := make([]*wokenTurn, 0, len(b.turns))
	for turn := range b.turns {
		if !exact || turn.id == target {
			turns = append(turns, turn)
		}
	}
	b.mu.Unlock()
	if priorFailure != nil {
		return priorFailure
	}
	if exact && len(turns) == 0 && target.expiresUnixMs > 0 && target.expiresUnixMs <= now {
		// A caller that committed before expiry may still be waiting after
		// it. An expired failure receipt cannot confirm launch exit.
		return errors.New("messages: stopped turn expired before exit could be checked")
	}
	// ended are the turns this pass refused; ending are those another pass
	// refused first, which settles their launch.
	var ended, ending []*wokenTurn
	for _, turn := range turns {
		if err := ctx.Err(); err != nil {
			return b.abandonTurns(ended, err)
		}
		if !exact && turn.check(ctx) == nil {
			continue
		}
		b.mu.Lock()
		_, live := b.turns[turn]
		ours := live && !turn.ended
		joining := turn.ended
		turn.ended = turn.ended || live
		b.mu.Unlock()
		turn.cancel()
		if ours {
			ended = append(ended, turn)
		} else if joining {
			ending = append(ending, turn)
		}
	}
	for i, turn := range ended {
		select {
		case <-turn.done:
		case <-ctx.Done():
			return b.abandonTurns(ended[i:], ctx.Err())
		}
		b.mu.Lock()
		launch := turn.launch
		b.mu.Unlock()
		err := launch.settle(ctx)
		b.mu.Lock()
		turn.launch = nil
		b.mu.Unlock()
		launch.drop()
		b.finishTurnSettlement(turn, err)
		if err != nil {
			return b.abandonTurns(ended[i+1:], err)
		}
	}
	for _, turn := range ending {
		select {
		case <-turn.settled:
			if turn.settleErr != nil {
				return turn.settleErr
			}
			continue
		case <-ctx.Done():
		}
		// The other recheck still settles this launch; this one's deadline
		// stops it.
		b.mu.Lock()
		launch := turn.launch
		kept := launch.keep()
		b.mu.Unlock()
		var err error
		if kept {
			err = launch.stop()
			launch.drop()
		}
		return errors.Join(ctx.Err(), err)
	}
	// Every refused turn has ended; a launch stopped at the deadline has
	// exited too.
	return nil
}

// finishTurnSettlement preserves a prior recheck's result for a concurrent
// Stop. The turn stays discoverable after session close until that result.
func (b *ownedMessageStarts) finishTurnSettlement(turn *wokenTurn, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err != nil && turn.id.expiresUnixMs > 0 {
		if b.turnExitFailures == nil {
			b.turnExitFailures = make(map[messageStartTurn]error)
		}
		b.turnExitFailures[turn.id] = err
	}
	turn.settleErr = err
	close(turn.settled)
	select {
	case <-turn.done:
		delete(b.turns, turn)
	default:
	}
}

func (b *ownedMessageStarts) pruneTurnExitFailuresLocked() int64 {
	clock := time.Now
	if b.d != nil && b.d.now != nil {
		clock = b.d.now
	}
	now := clock().UnixMilli()
	for id := range b.turnExitFailures {
		if id.expiresUnixMs <= now {
			delete(b.turnExitFailures, id)
		}
	}
	return now
}

// abandonTurns stops the launch of each refused turn whose settlement failed,
// and marks the turn so a launch attached later is stopped too.
func (b *ownedMessageStarts) abandonTurns(turns []*wokenTurn, cause error) error {
	failure := cause
	for _, turn := range turns {
		b.mu.Lock()
		launch := turn.launch
		turn.launch, turn.abandoned = nil, true
		b.mu.Unlock()
		var stopErr error
		if launch != nil {
			stopErr = launch.stop()
			launch.drop()
		}
		b.finishTurnSettlement(turn, errors.Join(cause, stopErr))
		if stopErr != nil {
			failure = errors.Join(failure, stopErr)
		}
	}
	return failure
}
