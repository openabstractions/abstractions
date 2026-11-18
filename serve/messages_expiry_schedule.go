package main

import (
	"container/heap"
	"container/list"
	"context"
	"errors"
	"os"
	"sync"
	"time"

	cas "github.com/openabstractions/abstraction-cas/go"
)

// The durable append-only pages remain the source of scheduled expirations.
// One runtime owns this projection for its state directory (RUN-R11).
// Reopening the store rebuilds it off the serving path, and an append only
// makes the scanner read the unread suffix of its last page and any new pages.
type messageExpirySchedule struct {
	mu                sync.Mutex
	passes            sync.Mutex
	wake              chan struct{}
	published         uint64
	scanned           uint64
	page              string
	offset            int
	backfilled        bool
	seen              map[string]bool
	scanRetry         time.Time
	scanFailure       error
	passRetry         time.Time
	prune             bool
	pruneRetry        time.Time
	pruneFailure      error
	due               messageExpiryHeap
	serial            uint64
	failedRecords     int
	recordFailure     error
	legacyStarts      map[messageExpiryIdentity]time.Time
	publishing        map[messageExpiryIdentity]int
	active            list.List
	byIdentity        map[messageExpiryIdentity]*list.Element
	nextActive        *list.Element
	progressSweep     *list.Element
	progressSweepOwed bool
	// Items whose delivery report waits for a slot in a full sender event
	// log, by that log's directory. A dropped entry resumes them.
	parked map[string][]messageExpiryItem
}

type messageExpiryIdentity struct{ key, token string }

func expiryIdentity(ref messagePointer) messageExpiryIdentity {
	return messageExpiryIdentity{ref.Key, ref.Token}
}

type messageExpiryItem struct {
	page        string
	offset      int
	id          messageExpiryIdentity
	expires     int64
	at          time.Time
	serial      uint64
	failed      bool
	legacyStart bool
}

type messageExpiryHeap []messageExpiryItem

func (q messageExpiryHeap) Len() int      { return len(q) }
func (q messageExpiryHeap) Swap(a, b int) { q[a], q[b] = q[b], q[a] }
func (q messageExpiryHeap) Less(a, b int) bool {
	if q[a].at.Equal(q[b].at) {
		return q[a].serial < q[b].serial
	}
	return q[a].at.Before(q[b].at)
}
func (q *messageExpiryHeap) Push(value any) { *q = append(*q, value.(messageExpiryItem)) }
func (q *messageExpiryHeap) Pop() any {
	last := len(*q) - 1
	value := (*q)[last]
	(*q)[last] = messageExpiryItem{}
	*q = (*q)[:last]
	return value
}

// beginExpiryPublication holds an index hint until the existing record and
// recovery writes finish. A ready timer can then examine a missing record
// without racing a native or forwarded acceptance still being published.
func (s *messageStore) beginExpiryPublication(ctx context.Context, ref messagePointer) (func(), error) {
	q, id := &s.expiry, expiryIdentity(ref)
	q.mu.Lock()
	if q.publishing == nil {
		q.publishing = make(map[messageExpiryIdentity]int)
	}
	q.publishing[id]++
	q.mu.Unlock()
	err := s.appendExpiry(ctx, ref)
	finish := func() {
		q.mu.Lock()
		if q.publishing[id]--; q.publishing[id] == 0 {
			delete(q.publishing, id)
		}
		if err == nil {
			q.addActive(ref)
		}
		// A failed append can have already added a reachable page or suffix.
		q.published++
		q.mu.Unlock()
		q.signal()
	}
	if err != nil {
		finish()
		return nil, err
	}
	return finish, nil
}

func (q *messageExpirySchedule) signal() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

// An older runtime could mark or detach all index hints before its Start
// audit. The existing retention pass or an exact expired-key read finds the
// original tombstone. Queue that observation without a new history scan.
func (s *messageStore) queueLegacyMessageStart(key string, r *messageRecord) {
	if r.Profile != "messages-expired@1" || !messageStartAuditPending(r.Audit, r.Start) {
		return
	}
	q, id := &s.expiry, messageExpiryIdentity{key, r.Token}
	q.mu.Lock()
	now := s.now()
	if until, present := q.legacyStarts[id]; present && (until.IsZero() || now.Before(until)) || q.byIdentity[id] != nil {
		q.mu.Unlock()
		return
	}
	if q.legacyStarts == nil {
		q.legacyStarts = make(map[messageExpiryIdentity]time.Time)
	}
	q.legacyStarts[id] = time.Time{}
	q.serial++
	heap.Push(&q.due, messageExpiryItem{id: id, at: now, serial: q.serial, legacyStart: true})
	q.mu.Unlock()
	q.signal()
}

func (q *messageExpirySchedule) startAuditParked(id messageExpiryIdentity, now time.Time) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return now.Before(q.legacyStarts[id])
}

// parkStartAudit runs under mu. A zero value means a legacy audit is in the
// heap. A later time also keeps a reachable unsettled hint intact.
func (q *messageExpirySchedule) parkStartAudit(id messageExpiryIdentity, now time.Time) {
	if q.legacyStarts == nil {
		q.legacyStarts = make(map[messageExpiryIdentity]time.Time)
	}
	q.legacyStarts[id] = now.Add(runtimeRecordInterval)
}

// addActive and removeActive run under mu. A page may contain a repeated
// pointer to one acceptance, but live work reconciles that identity once.
func (q *messageExpirySchedule) addActive(ref messagePointer) bool {
	id := expiryIdentity(ref)
	if ref.Alias || ref.Expired || q.byIdentity[id] != nil {
		return false
	}
	if q.byIdentity == nil {
		q.byIdentity = make(map[messageExpiryIdentity]*list.Element)
	}
	q.byIdentity[id] = q.active.PushBack(messagePointer{Key: ref.Key, Token: ref.Token})
	return true
}

func (q *messageExpirySchedule) removeActive(ref messagePointer) {
	id := expiryIdentity(ref)
	row := q.byIdentity[id]
	if row == nil {
		return
	}
	if q.nextActive == row {
		q.nextActive = row.Next()
	}
	if q.progressSweep == row {
		q.progressSweep = row.Next()
	}
	q.active.Remove(row)
	delete(q.byIdentity, id)
}

// progressRefs feeds the existing audit, policy, notice, start and forwarding
// owners a bounded rotation without opening the expiry index from a read.
func (q *messageExpirySchedule) progressRefs() []messagePointer {
	q.mu.Lock()
	defer q.mu.Unlock()
	row := q.nextActive
	if row == nil || q.active.Len() <= messageExpiryWork {
		row = q.active.Front()
	}
	refs := make([]messagePointer, 0, min(q.active.Len(), messageExpiryWork))
	for row != nil && len(refs) < messageExpiryWork {
		refs = append(refs, row.Value.(messagePointer))
		row = row.Next()
	}
	q.nextActive = row
	return refs
}

// scanExpirySlice copies one existing page or suffix. The cursor is advanced
// only after incorporating that data. An append during the read leaves its
// generation pending, including an append to the same tail page.
func (s *messageStore) scanExpirySlice(ctx context.Context, generation uint64, token string, offset int) error {
	q := &s.expiry
	if token == "" {
		raw, err := cas.ReadLimitContext(ctx, s.expiryHeadPath(), 4096)
		if err != nil {
			return err
		}
		head, err := readMessageExpiryHead(raw)
		if err != nil {
			return err
		}
		token = head.First
	}
	if token == "" {
		q.mu.Lock()
		q.finishScan(generation)
		q.mu.Unlock()
		return nil
	}
	if s.inspect != nil {
		s.inspect("expiry_page_read", 1)
	}
	raw, err := cas.ReadLimitContext(ctx, s.expiryPagePath(token), 128<<10)
	if err != nil {
		return err
	}
	if raw == nil {
		return os.ErrNotExist
	}
	page, err := readMessageExpiryPage(raw)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if offset > len(page.Entries) || page.Next != "" && (page.Next == token || q.seen[page.Next]) {
		return errors.New("messages: invalid expiry cursor")
	}
	if !q.seen[token] && len(q.seen) >= messageRetainedPages {
		return errors.New("messages: expiry chain does not end")
	}
	if q.seen == nil {
		q.seen = make(map[string]bool)
	}
	q.seen[token] = true
	end := min(len(page.Entries), offset+messageExpiryWork)
	for i := offset; i < end; i++ {
		ref := page.Entries[i]
		if !ref.Expired {
			q.serial++
			heap.Push(&q.due, messageExpiryItem{page: token, offset: i, serial: q.serial,
				id: expiryIdentity(ref), expires: ref.ExpiresUnixMs, at: time.UnixMilli(ref.ExpiresUnixMs)})
			if q.addActive(ref) && q.publishing[expiryIdentity(ref)] == 0 {
				// Startup recovery reads only retained non-alias records.
				// A live writer publishes its edge after its canonical CAS.
				s.progress.publish(false, false, expiryIdentity(ref))
			}
		}
	}
	q.page, q.offset = token, end
	if end == len(page.Entries) {
		if page.Next != "" {
			q.page, q.offset = page.Next, 0
		} else {
			q.finishScan(generation)
		}
	}
	return nil
}

func (q *messageExpirySchedule) finishScan(generation uint64) {
	q.scanned = generation
	if !q.backfilled {
		q.backfilled = true
		q.prune = true
	}
}

// Retry a single unreadable or still-owned item after the old progress cadence.
// Ready work behind it remains eligible in the same pass.
const messageExpiryRetry = time.Second

// expiryBlockedOn names the full sender event log an unsettled expiry item
// waits for: its record has nothing left but a pending delivery report, kept
// because that log had no slot. Called under q.mu; it takes the progress lock
// inside and reads no storage.
func (s *messageStore) expiryBlockedOn(item messageExpiryItem, err error, publishing, reportOnly bool) string {
	if err != nil || publishing || item.legacyStart || !reportOnly {
		return ""
	}
	return s.progress.blockedOn(item.id)
}

// resumeRecord makes the parked expiry item of one record due now: its report
// reached the sender's log by another path, a reservation or a fold.
func (q *messageExpirySchedule) resumeRecord(id messageExpiryIdentity, now time.Time) {
	resumed := false
	q.mu.Lock()
	for dir, items := range q.parked {
		kept := items[:0]
		for _, item := range items {
			if item.id == id {
				item.at = now
				heap.Push(&q.due, item)
				resumed = true
				continue
			}
			kept = append(kept, item)
		}
		if len(kept) == 0 {
			delete(q.parked, dir)
		} else {
			q.parked[dir] = kept
		}
	}
	q.mu.Unlock()
	if resumed {
		q.signal()
	}
}

// resumeBlocked makes every expiry item waiting for this event log due now.
func (q *messageExpirySchedule) resumeBlocked(dir string, now time.Time) {
	q.mu.Lock()
	items := q.parked[dir]
	delete(q.parked, dir)
	for _, item := range items {
		item.at = now
		heap.Push(&q.due, item)
	}
	q.mu.Unlock()
	if len(items) != 0 {
		q.signal()
	}
}

// Let already proved entries proceed when a later page cannot be read. An
// ordinary startup still establishes the complete deadline order first.
func (q *messageExpirySchedule) canExpire() bool {
	return q.backfilled || q.scanFailure != nil
}

func (s *messageStore) nextExpiry() (time.Time, bool) {
	q := &s.expiry
	q.mu.Lock()
	defer q.mu.Unlock()
	var at time.Time
	var known bool
	include := func(next time.Time) {
		if !known || next.Before(at) {
			at, known = next, true
		}
	}
	if q.scanned != q.published {
		include(q.scanRetry)
	}
	if q.canExpire() && len(q.due) != 0 {
		include(q.due[0].at)
	}
	if q.prune && q.scanned == q.published {
		include(q.pruneRetry)
	}
	if !q.passRetry.IsZero() && (!known || at.Before(q.passRetry)) {
		return q.passRetry, true
	}
	return at, known
}

// runExpiryStep belongs to the expiry timer. It bounds discovery and work, and
// keeps each completed record's durable page mark even if a later record loses
// the pass budget. No record work runs under the head or page lock.
func (s *messageStore) runExpiryStep(ctx context.Context, recoverStart func(context.Context, messageExpiryIdentity) (bool, error)) (result error) {
	q := &s.expiry
	if !q.passes.TryLock() {
		return nil
	}
	defer q.passes.Unlock()
	q.mu.Lock()
	if s.now().Before(q.passRetry) {
		q.mu.Unlock()
		return context.DeadlineExceeded
	}
	q.passRetry = time.Time{}
	version, token, offset := q.published, q.page, q.offset
	scan := version != q.scanned && !s.now().Before(q.scanRetry)
	q.mu.Unlock()
	defer func() {
		// A spent pass leaves the next cursor and every queued item intact.
		// Its deadline warrants one retry, even if the remaining items are
		// already due. A normal bounded slice keeps working while healthy.
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			q.mu.Lock()
			q.passRetry = s.now().Add(messageExpiryRetry)
			q.mu.Unlock()
			if !errors.Is(result, context.DeadlineExceeded) {
				result = errors.Join(result, ctx.Err())
			}
		}
	}()
	var problem error
	if scan {
		problem = s.scanExpirySlice(ctx, version, token, offset)
		q.mu.Lock()
		if problem == nil {
			q.scanRetry = time.Time{}
			q.scanFailure = nil
		} else if !errors.Is(problem, context.Canceled) {
			q.scanRetry = s.now().Add(messageExpiryRetry)
			q.scanFailure = problem
		}
		q.mu.Unlock()
	}
	for range messageExpiryWork {
		if err := ctx.Err(); err != nil {
			return errors.Join(problem, err)
		}
		q.mu.Lock()
		if !q.canExpire() || len(q.due) == 0 || s.now().Before(q.due[0].at) {
			q.mu.Unlock()
			break
		}
		item := heap.Pop(&q.due).(messageExpiryItem)
		if until := q.legacyStarts[item.id]; s.now().Before(until) {
			item.at = until
			heap.Push(&q.due, item)
			q.mu.Unlock()
			continue
		}
		publishing := q.publishing[item.id] != 0
		q.mu.Unlock()
		ref := messagePointer{Key: item.id.key, Token: item.id.token, ExpiresUnixMs: item.expires}
		var settled, allDone, reportOnly bool
		var err error
		if !publishing && !item.legacyStart {
			s.progress.beginAttempt(item.id)
		}
		if !publishing {
			if item.legacyStart {
				settled, err = recoverStart(ctx, item.id)
			} else {
				settled, reportOnly, err = s.expireScheduledRecord(ctx, ref)
				if settled && err == nil {
					allDone, err = s.markExpiryEntry(ctx, item)
				}
			}
		}
		unblocked := s.progress.endAttempt(item.id)
		q.mu.Lock()
		contradiction := item.legacyStart && errors.Is(err, errLegacyStartAuditContradiction)
		completed := settled && err == nil
		if item.failed && (completed || contradiction || !item.legacyStart && err == nil && !publishing) {
			item.failed = false
			q.failedRecords--
			if q.failedRecords == 0 {
				q.recordFailure = nil
			}
		}
		if contradiction {
			// Log this observation and take it out of the timer. Existing
			// retention or another exact read may rediscover it later.
			q.parkStartAudit(item.id, s.now())
		} else if completed {
			if item.legacyStart || !q.legacyStarts[item.id].IsZero() {
				delete(q.legacyStarts, item.id)
			}
			if !item.legacyStart {
				q.removeActive(ref)
				q.prune = q.prune || allDone
			}
		} else if dir := s.expiryBlockedOn(item, err, publishing, reportOnly); dir != "" && unblocked {
			// The log made room or took the report during this attempt,
			// before the block was recorded: the block may be stale.
			item.at = s.now()
			heap.Push(&q.due, item)
		} else if dir != "" {
			// The record waits for its sender's full event log. That log's
			// dropped entry resumes it (resumeBlocked); no timer polls it.
			if q.parked == nil {
				q.parked = make(map[string][]messageExpiryItem)
			}
			q.parked[dir] = append(q.parked[dir], item)
		} else {
			if !errors.Is(err, context.Canceled) {
				item.at = s.now().Add(messageExpiryRetry)
				if err != nil {
					if !item.failed {
						q.failedRecords++
						item.failed = true
					}
					q.recordFailure = err
				}
			}
			heap.Push(&q.due, item)
		}
		q.mu.Unlock()
		if problem == nil {
			problem = err
		}
	}
	q.mu.Lock()
	prune := q.prune && q.scanned == q.published && !s.now().Before(q.pruneRetry)
	q.mu.Unlock()
	if prune && ctx.Err() == nil {
		page, empty, err := s.pruneExpiryHead(ctx)
		q.mu.Lock()
		if err == nil {
			delete(q.seen, page)
			if empty {
				q.page, q.offset = "", 0
			}
			q.prune = page != "" && !empty
			q.pruneRetry = time.Time{}
			q.pruneFailure = nil
		} else {
			q.pruneRetry = s.now().Add(messageExpiryRetry)
			q.pruneFailure = err
		}
		q.mu.Unlock()
		if problem == nil {
			problem = err
		}
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, err := range []error{problem, q.scanFailure, q.recordFailure, q.pruneFailure} {
		if err != nil {
			return err
		}
	}
	return nil
}
