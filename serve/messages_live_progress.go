package main

import (
	"context"
	"errors"
	"log"
	"sort"
	"sync"
	"time"
)

type messageStartConfigSubscription struct {
	changes <-chan struct{}
	cause   func() error
	stop    func()
}

type messageStartConfigSource func(context.Context) (messageStartConfigSubscription, error)

// messageProgressChanges is the in-process edge from durable owners to the
// one progress subscriber. Capture and clear under the same lock as publication:
// a commit during a pass remains in the next batch.
type messageProgressChanges struct {
	mu        sync.Mutex
	wake      chan struct{}
	records   map[messageExpiryIdentity]struct{}
	receivers map[string]struct{}
	uncertain map[messageExpiryIdentity]struct{}
	all       bool // An actual Rights, registration, presence or pairing change.
	loops     bool // A committed loop stop still needs its separate audit.
	// Pending delivery or task-state work with no event slot can resume
	// only when its actor's event page actually drops an entry.
	blocked map[string]map[messageExpiryIdentity]struct{}
	// attempts holds the records an expiry attempt is working on. An unblock
	// during the attempt marks its record, and the attempt then stays due
	// instead of parking behind a block that may be stale.
	attempts map[messageExpiryIdentity]bool
}

func (c *messageProgressChanges) beginAttempt(id messageExpiryIdentity) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.attempts == nil {
		c.attempts = make(map[messageExpiryIdentity]bool)
	}
	c.attempts[id] = false
}

// endAttempt reports whether the record was unblocked during its attempt.
func (c *messageProgressChanges) endAttempt(id messageExpiryIdentity) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	unblocked := c.attempts[id]
	delete(c.attempts, id)
	return unblocked
}

func (c *messageProgressChanges) markAttemptLocked(id messageExpiryIdentity) {
	if _, ok := c.attempts[id]; ok {
		c.attempts[id] = true
	}
}

func (c *messageProgressChanges) publish(all, loops bool, ids ...messageExpiryIdentity) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.wake == nil {
		return
	}
	if len(ids) != 0 && c.records == nil {
		c.records = make(map[messageExpiryIdentity]struct{})
	}
	for _, id := range ids {
		if id.key != "" && id.token != "" {
			c.records[id] = struct{}{}
		}
	}
	c.all, c.loops = c.all || all, c.loops || loops
	c.signalLocked()
}

func (c *messageProgressChanges) receiverChanged(application string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.receivers == nil {
		c.receivers = make(map[string]struct{})
	}
	c.receivers[application] = struct{}{}
	c.signalLocked()
}

// Publication was attempted without a definite result for its indexes.
// The subscriber verifies exact durable bytes after the producer leaves.
func (c *messageProgressChanges) verifyAcceptance(key, token string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.uncertain == nil {
		c.uncertain = make(map[messageExpiryIdentity]struct{})
	}
	c.uncertain[messageExpiryIdentity{key, token}] = struct{}{}
	c.signalLocked()
}

func (c *messageProgressChanges) signalLocked() {
	if len(c.records) != 0 || len(c.receivers) != 0 || len(c.uncertain) != 0 || c.all || c.loops {
		select {
		case c.wake <- struct{}{}:
		default:
		}
	}
}

func (c *messageProgressChanges) blockEvent(eventDir string, id messageExpiryIdentity) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.blocked == nil {
		c.blocked = make(map[string]map[messageExpiryIdentity]struct{})
	}
	if c.blocked[eventDir] == nil {
		c.blocked[eventDir] = make(map[messageExpiryIdentity]struct{})
	}
	c.blocked[eventDir][id] = struct{}{}
}

func (c *messageProgressChanges) unblockEvent(eventDir string, id messageExpiryIdentity) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.blocked[eventDir], id)
	c.markAttemptLocked(id)
	if len(c.blocked[eventDir]) == 0 {
		delete(c.blocked, eventDir)
	}
}

// unblockRecord forgets every full-log wait of one record.
func (c *messageProgressChanges) unblockRecord(id messageExpiryIdentity) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.markAttemptLocked(id)
	for dir, waiting := range c.blocked {
		delete(waiting, id)
		if len(waiting) == 0 {
			delete(c.blocked, dir)
		}
	}
}

// blockedOn names the event log directory whose full log holds this record's
// work, or "" when none does.
func (c *messageProgressChanges) blockedOn(id messageExpiryIdentity) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	for dir, waiting := range c.blocked {
		if _, ok := waiting[id]; ok {
			return dir
		}
	}
	return ""
}

func (c *messageProgressChanges) deliveryCapacity(eventDir string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	waiting := c.blocked[eventDir]
	if len(waiting) == 0 {
		return
	}
	if c.records == nil {
		c.records = make(map[messageExpiryIdentity]struct{})
	}
	for id := range waiting {
		c.records[id] = struct{}{}
		c.markAttemptLocked(id)
	}
	delete(c.blocked, eventDir)
	c.signalLocked()
}

func (c *messageProgressChanges) take() (map[messageExpiryIdentity]struct{}, map[string]struct{}, map[messageExpiryIdentity]struct{}, bool, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	records, uncertain, receivers, all, loops := c.records, c.uncertain, c.receivers, c.all, c.loops
	c.records, c.uncertain, c.receivers, c.all, c.loops = nil, nil, nil, false, false
	return records, receivers, uncertain, all, loops
}

type messageProgressScope struct {
	store *messageStore
	id    messageExpiryIdentity
}
type messageProgressScopeKey struct{}

func (s *messageStore) progressRecordChanged(ctx context.Context, key, token string) {
	id := messageExpiryIdentity{key, token}
	if scope, _ := ctx.Value(messageProgressScopeKey{}).(messageProgressScope); scope.store == s && scope.id == id {
		// This exact record is already being reconciled synchronously. A
		// different record or an asynchronous turn outcome is a fresh edge.
		return
	}
	s.progress.publish(false, false, id)
}

// A real broad authority edge restarts this bounded walk. Page references
// are copied only for the current slice and never held while applying policy.
func (q *messageExpirySchedule) startProgressSweep() {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.progressSweep == nil {
		q.progressSweep = q.active.Front()
	} else {
		// Finish the existing slice and remember one broad recheck for
		// all rows already visited under an earlier authority snapshot.
		q.progressSweepOwed = true
	}
}

func (q *messageExpirySchedule) takeProgressSweep(left int) (refs []messagePointer, more bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for q.progressSweep != nil && len(refs) < left {
		refs = append(refs, q.progressSweep.Value.(messagePointer))
		q.progressSweep = q.progressSweep.Next()
	}
	if q.progressSweep == nil && q.progressSweepOwed {
		q.progressSweepOwed = false
		q.progressSweep = q.active.Front()
	}
	return refs, q.progressSweep != nil
}

func (q *messageExpirySchedule) nextProgressWork(pending map[messageExpiryIdentity]int) ([]messagePointer, bool) {
	// Keep dedicated space for exact arrivals so a broad invalidation
	// can't hide their work, and for broad work during continuous arrivals.
	swept, more := q.takeProgressSweep(messageExpiryWork - min(len(pending), messageExpiryWork/2))
	refs := make([]messagePointer, 0, min(len(swept)+len(pending), messageExpiryWork))
	for _, ref := range swept {
		if _, exact := pending[expiryIdentity(ref)]; !exact {
			refs = append(refs, ref)
		}
	}
	for id := range pending {
		if len(refs) == messageExpiryWork {
			return refs, true
		}
		refs = append(refs, messagePointer{Key: id.key, Token: id.token})
	}
	return refs, more
}

type messageProgressDeadlines struct {
	answer           map[messageExpiryIdentity]int64
	forward          map[messageExpiryIdentity]int64
	retry            map[messageExpiryIdentity]messageProgressRetry
	verify           map[messageExpiryIdentity]messageProgressRetry
	forwardRetry     map[messageExpiryIdentity]int
	loopRetry        messageProgressRetry
	configRetry      messageProgressRetry
	configWatchRetry messageProgressRetry
	waitingStart     map[messageExpiryIdentity]string
}

type messageProgressRetry struct {
	at      int64
	attempt int
}

// Retry only the exact unresolved occurrence. Settings, loop and forward
// work park after these attempts and wait for a new owner event; a message
// record is tried until it succeeds or expires.
const messageProgressRecoveryAttempts = 3

func messageProgressRetryAt(now int64, attempt int) int64 {
	return now + (messageExpiryRetry << min(attempt-1, messageProgressRetryDoublings)).Milliseconds()
}

// messageProgressRetryDoublings caps a failing record's retry distance at
// messageExpiryRetry doubled this many times.
const messageProgressRetryDoublings = 8

// messageProgressDeliverable reports a record that has not expired.
func messageProgressDeliverable(ref messagePointer, row messageProgressRecord, now int64) bool {
	if ref.ExpiresUnixMs != 0 && now >= ref.ExpiresUnixMs {
		return false
	}
	return row.record == nil || row.record.ExpiresUnixMs == 0 || now < row.record.ExpiresUnixMs
}

func messageProgressCause(err error, auditPending bool) string {
	if err != nil {
		return err.Error()
	}
	if auditPending {
		return "audit record pending"
	}
	return "unknown"
}

func (w *messageProgressDeadlines) update(id messageExpiryIdentity, row messageProgressRecord, now int64) {
	delete(w.answer, id)
	delete(w.forward, id)
	delete(w.waitingStart, id)
	if row.waitingReceiver != "" {
		w.waitingStart[id] = row.waitingReceiver
	}
	if row.answerAt != 0 {
		// The receipt may have become due during this handling. The
		// exact deadline gets its attempt before it can be removed.
		w.answer[id] = row.answerAt
	}
	if row.record != nil && row.record.Forward != nil && row.record.Delivery == nil && !row.record.Alias {
		w.forward[id] = max(now, row.record.Forward.NextObserveAt)
	} else {
		delete(w.forwardRetry, id)
	}
}

func (w *messageProgressDeadlines) next(now time.Time) (time.Duration, bool) {
	var next int64
	var known bool
	for _, deadlines := range []map[messageExpiryIdentity]int64{w.answer, w.forward} {
		for _, at := range deadlines {
			if !known || at < next {
				next, known = at, true
			}
		}
	}
	for _, due := range []map[messageExpiryIdentity]messageProgressRetry{w.retry, w.verify} {
		for _, retry := range due {
			if !known || retry.at < next {
				next, known = retry.at, true
			}
		}
	}
	for _, retry := range []messageProgressRetry{w.loopRetry, w.configRetry, w.configWatchRetry} {
		if at := retry.at; at != 0 && (!known || at < next) {
			next, known = at, true
		}
	}
	return time.UnixMilli(next).Sub(now), known
}

func (h *applicationsHost) runMessageChanges() {
	s := h.messages
	due := messageProgressDeadlines{
		answer:       make(map[messageExpiryIdentity]int64),
		forward:      make(map[messageExpiryIdentity]int64),
		retry:        make(map[messageExpiryIdentity]messageProgressRetry),
		verify:       make(map[messageExpiryIdentity]messageProgressRetry),
		forwardRetry: make(map[messageExpiryIdentity]int),
		waitingStart: make(map[messageExpiryIdentity]string),
	}
	var presenceWake <-chan struct{}
	if h.directory != nil {
		presenceWake = h.directory.presenceDeadlineChanged
	}
	var configWatch messageStartConfigSubscription
	var settings messageStartSettings
	haveSettings := false
	if h.messageStartConfig != nil {
		configWatch = due.connectMessageStartConfig(h, 0)
	}
	defer func() {
		if configWatch.stop != nil {
			configWatch.stop()
		}
	}()
	var timer *time.Timer
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	progressFailure, forwardFailure := "", ""
	pending := make(map[messageExpiryIdentity]int)
	more := false
	for h.ctx.Err() == nil {
		delay, dueKnown := due.next(s.now())
		if h.directory != nil {
			if at := h.directory.nextMessagePresenceDeadline(h.ctx); !at.IsZero() {
				if leaseDelay := at.Sub(h.directory.now()); !dueKnown || leaseDelay < delay {
					delay, dueKnown = leaseDelay, true
				}
			}
			if at := h.directory.nextReconnectBound(h.ctx); !at.IsZero() {
				if boundDelay := at.Sub(h.directory.now()); !dueKnown || boundDelay < delay {
					delay, dueKnown = boundDelay, true
				}
			}
		}
		if more {
			delay, dueKnown = 0, true
		}
		var timerC <-chan time.Time
		if dueKnown {
			if timer == nil {
				timer = time.NewTimer(max(0, delay))
			} else {
				timer.Reset(max(0, delay))
			}
			timerC = timer.C
		}
		configChanged := false
		select {
		case <-h.ctx.Done():
			return
		case <-s.progress.wake:
		case <-presenceWake:
		case _, open := <-configWatch.changes:
			if !open {
				if h.report != nil {
					cause := "source closed"
					if configWatch.cause != nil {
						if err := configWatch.cause(); err != nil {
							cause = messageProgressFailureClass(err)
						}
					}
					h.report(errors.New("messages: start settings observation ended: " + cause))
				}
				configWatch.stop()
				configWatch = messageStartConfigSubscription{}
				haveSettings = false
				due.configWatchRetry = messageProgressRetry{at: messageProgressRetryAt(s.now().UnixMilli(), 1), attempt: 1}
			} else {
				configChanged = true
			}
		case <-timerC:
		}
		if timerC != nil {
			timer.Stop()
		}
		if h.ctx.Err() != nil {
			return
		}
		if h.directory != nil {
			h.directory.lapseMessagePresence(h.ctx)
			h.directory.settleReconnectAtBound(h.ctx)
		}
		records, receivers, uncertain, all, loops := s.progress.take()
		for id := range uncertain {
			due.verify[id] = messageProgressRetry{}
		}
		due.verifyAcceptances(h, pending)
		if len(receivers) > 0 {
			for id, receiver := range due.waitingStart {
				if _, changed := receivers[receiver]; changed {
					log.Printf("messages: %s changed; its waiting message %s is decided again", receiver, id.key)
					h.startAtPresenceChange(id)
					delete(due.retry, id)
					pending[id] = 0
				}
			}
		}
		now := s.now().UnixMilli()
		if retry := due.configWatchRetry; retry.at != 0 && retry.at <= now {
			configWatch = due.connectMessageStartConfig(h, retry.attempt)
			// A replacement source does not replay changes from the gap.
			// Observe the effective settings before parking the source again.
			configChanged = configChanged || configWatch.changes != nil
		}
		if configChanged || due.configRetry.at != 0 && due.configRetry.at <= now {
			retry := due.configRetry
			due.configRetry = messageProgressRetry{}
			if configChanged {
				retry.attempt = 0
			}
			if len(due.waitingStart) == 0 {
				haveSettings = false
			} else {
				work, cancel := context.WithTimeout(h.ctx, decisionBudget)
				current, err := h.readMessageStartSettings(work, "")
				cancel()
				if err != nil {
					if retry.attempt < messageProgressRecoveryAttempts && h.ctx.Err() == nil {
						retry.attempt++
						retry.at = messageProgressRetryAt(now, retry.attempt)
						due.configRetry = retry
					}
				} else if !haveSettings || current != settings {
					settings, haveSettings = current, true
					for id := range due.waitingStart {
						pending[id] = 0
					}
				}
			}
		}
		for id := range records {
			pending[id] = 0
		}
		if all {
			s.expiry.startProgressSweep()
		}
		for id, at := range due.answer {
			if at <= now {
				delete(due.answer, id)
				pending[id] = 0
			}
		}
		for id, retry := range due.retry {
			if retry.at > now {
				continue
			}
			delete(due.retry, id)
			if _, changed := pending[id]; !changed && !all {
				pending[id] = retry.attempt
			}
		}
		if !haveSettings && len(pending) > 0 && configWatch.changes != nil {
			work, cancel := context.WithTimeout(h.ctx, decisionBudget)
			var err error
			settings, err = h.readMessageStartSettings(work, "")
			cancel()
			haveSettings = err == nil
		}
		var refs []messagePointer
		refs, more = s.expiry.nextProgressWork(pending)
		if len(refs) != 0 {
			err := h.reconcileMessageChanges(h.ctx, refs, &due, pending)
			progressFailure = h.reportMessageResult(progressFailure, "live progress", err)
		}
		if loops || due.loopRetry.at != 0 && due.loopRetry.at <= now {
			due.flushLoopActivity(h, loops)
		}
		if err, worked := h.observeDueMessageForwards(h.ctx, &due); worked {
			forwardFailure = h.reportMessageResult(forwardFailure, "forward delivery", err)
		}
	}
}

func (w *messageProgressDeadlines) verifyAcceptances(h *applicationsHost, pending map[messageExpiryIdentity]int) {
	now := h.messages.now().UnixMilli()
	remaining := messageExpiryWork / 2
	for id, retry := range w.verify {
		if remaining == 0 || h.ctx.Err() != nil {
			return
		}
		if retry.at > now {
			continue
		}
		remaining--
		delete(w.verify, id)
		work, cancel := context.WithTimeout(h.ctx, decisionBudget)
		record, err := h.messages.readRecord(work, id.key)
		if err == nil && record != nil && record.Token == id.token && !record.Alias {
			pending[id] = 0
			if record.TargetKey != "" && record.TargetToken != "" {
				pending[messageExpiryIdentity{record.TargetKey, record.TargetToken}] = 0
			}
			var visible bool
			visible, err = h.messages.acceptanceQueueVisible(work, id.key, record)
			if err == nil {
				err = work.Err()
			}
			if visible && err == nil {
				h.messages.advance()
			}
		}
		cancel()
		if err != nil {
			if retry.attempt < messageProgressRecoveryAttempts && h.ctx.Err() == nil {
				retry.attempt++
				retry.at = messageProgressRetryAt(now, retry.attempt)
				w.verify[id] = retry
			}
		}
	}
}

func (w *messageProgressDeadlines) connectMessageStartConfig(h *applicationsHost, attempt int) messageStartConfigSubscription {
	w.configWatchRetry = messageProgressRetry{}
	subscription, err := h.messageStartConfig(h.ctx)
	if err == nil {
		return subscription
	}
	if h.report != nil && h.ctx.Err() == nil {
		h.report(errors.New("messages: start settings observation unavailable: " + messageProgressFailureClass(err)))
	}
	if attempt < messageProgressRecoveryAttempts && h.ctx.Err() == nil {
		attempt++
		w.configWatchRetry = messageProgressRetry{at: messageProgressRetryAt(h.messages.now().UnixMilli(), attempt), attempt: attempt}
	}
	return messageStartConfigSubscription{}
}

func (h *applicationsHost) reconcileMessageChanges(ctx context.Context, refs []messagePointer, due *messageProgressDeadlines, retrying map[messageExpiryIdentity]int) error {
	s := h.messages
	if s.inspect != nil {
		s.inspect("progress_pass", len(refs))
		defer s.inspect("progress_pass_done", len(refs))
	}
	pass := newMessageProgressPass()
	var result error
	for i, ref := range refs {
		if err := ctx.Err(); err != nil {
			return errors.Join(result, err)
		}
		if s.inspect != nil {
			s.inspect("progress_record", i)
		}
		id := expiryIdentity(ref)
		// The loop is OA's own work: no caller waits, so its decisions take
		// the time they need.
		scoped := withOwnedBackgroundWork(context.WithValue(ctx, messageProgressScopeKey{}, messageProgressScope{store: s, id: id}))
		attempt := retrying[id] + 1
		delete(retrying, id)
		delete(due.retry, id)
		// A record lasts as long as the subscriber. One slower than the
		// decision budget writes a log line, so a stuck record shows.
		started := time.Now()
		row, err := h.progressMessageRecord(scoped, ref, pass)
		if errors.Is(err, errMessageChatHeld) {
			// Waiting behind the chat's woken turn is no failed attempt; the
			// turn's end wakes this record.
			err = nil
		}
		startAgain := int64(0)
		if errors.Is(err, errMessageStartLater) && row.record != nil && row.record.Start != nil && row.record.Start.State == "unknown" && row.record.Start.Again > s.now().UnixMilli() {
			// The start waits for its own time: no failed attempt. The
			// loop's one timer wakes the record then.
			startAgain, err = row.record.Start.Again, nil
		}
		if took := time.Since(started); took > decisionBudget {
			log.Printf("messages: one record's progress took %s", took.Round(time.Millisecond))
		}
		now := s.now().UnixMilli()
		if err == nil || row.record != nil {
			due.update(id, row, now)
		}
		if startAgain != 0 {
			due.retry[id] = messageProgressRetry{at: startAgain}
		}
		if err != nil || row.auditPending {
			// A record that can still be delivered is tried again, further
			// apart each time, until it succeeds or expires; an expired one
			// gets the recovery attempts. Nothing is scheduled once it
			// succeeds.
			if ctx.Err() == nil && (attempt <= messageProgressRecoveryAttempts || messageProgressDeliverable(ref, row, now)) {
				due.retry[id] = messageProgressRetry{at: messageProgressRetryAt(now, attempt), attempt: attempt}
			}
			// A receiver whose enrollment follows its replaced file waits;
			// that is no failure.
			if attempt == 1 && !errors.Is(err, errMessageReceiverFollowing) {
				log.Printf("messages: progress of message %s failed; trying again until it succeeds or expires: %v", id.key, messageProgressCause(err, row.auditPending))
			}
		} else if attempt > 1 {
			log.Printf("messages: progress of message %s recovered after %d attempts", id.key, attempt)
		}
		if !errors.Is(err, errMessageReceiverFollowing) {
			result = errors.Join(result, err)
		}
	}
	return result
}

func (w *messageProgressDeadlines) flushLoopActivity(h *applicationsHost, changed bool) {
	retry := w.loopRetry
	w.loopRetry = messageProgressRetry{}
	if changed {
		retry.attempt = 0
	}
	work, cancel := context.WithTimeout(h.ctx, messageProgressBudget)
	err := h.flushMessageLoopActivity(work)
	cancel()
	if err == nil || h.ctx.Err() != nil {
		return
	}
	if h.report != nil {
		h.report(err)
	}
	if retry.attempt < messageProgressRecoveryAttempts {
		retry.attempt++
		retry.at = messageProgressRetryAt(h.messages.now().UnixMilli(), retry.attempt)
		w.loopRetry = retry
	}
}

// The deployed peer exposes one bounded ObserveDelivery request, with no
// durable remote watch or change cursor. Only exact unsettled held forwards
// retain their existing absolute observation due time. This branch neither
// scans local messages nor wakes their progress if remote evidence is unchanged.
func (h *applicationsHost) observeDueMessageForwards(ctx context.Context, schedules *messageProgressDeadlines) (error, bool) {
	now := h.messages.now().UnixMilli()
	pending := schedules.forward
	type observation struct {
		id messageExpiryIdentity
		at int64
	}
	var due []observation
	for id, at := range pending {
		if at <= now {
			due = append(due, observation{id, at})
		}
	}
	sort.Slice(due, func(i, j int) bool {
		if due[i].at != due[j].at {
			return due[i].at < due[j].at
		}
		return due[i].id.key < due[j].id.key
	})
	due = due[:min(4, len(due))]
	var workers sync.WaitGroup
	results := make([]error, len(due))
	for i, item := range due {
		id := item.id
		delete(pending, id)
		claimed, next, err := h.messages.claimForwardObservationAt(ctx, id.key, id.token)
		if err != nil {
			if attempt := schedules.forwardRetry[id] + 1; attempt <= messageProgressRecoveryAttempts && ctx.Err() == nil {
				schedules.forwardRetry[id] = attempt
				pending[id] = messageProgressRetryAt(now, attempt)
			} else {
				delete(schedules.forwardRetry, id)
			}
			results[i] = err
			continue
		}
		delete(schedules.forwardRetry, id)
		if next != 0 {
			pending[id] = next
		}
		if !claimed {
			continue
		}
		workers.Go(func() {
			record, err := h.messages.readRecord(ctx, id.key)
			if err == nil && record != nil && record.Token == id.token {
				err = h.observeForwardDelivery(ctx, id.key, record)
			}
			results[i] = err
		})
	}
	workers.Wait()
	return errors.Join(results...), len(due) != 0
}

func (d *applicationDirectory) nextMessagePresenceDeadline(ctx context.Context) time.Time {
	if !d.lockRead(ctx) {
		return time.Time{}
	}
	defer d.mu.RUnlock()
	// The native inbox owner already owns process exit and lease expiry
	// when attached. The directory's absolute lease is the only due work
	// when a program announced but did not open an inbox.
	if d.nativeInboxes != nil {
		return time.Time{}
	}
	var first time.Time
	for _, lease := range d.instances {
		if lease.hold == nil && (first.IsZero() || lease.deadline.Before(first)) {
			first = lease.deadline
		}
	}
	return first
}

func (d *applicationDirectory) lapseMessagePresence(ctx context.Context) {
	at := d.nextMessagePresenceDeadline(ctx)
	if at.IsZero() || d.now().Before(at) || !d.lock(ctx) {
		return
	}
	defer d.unlock()
	d.expireLocked()
}
