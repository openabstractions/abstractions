package main

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	askswire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	identity "github.com/openabstractions/abstraction-identity"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	watch "github.com/openabstractions/abstraction-watch/go"
)

// Agent admission reuse (architect ruling 2026-11-28, agent admission reuse).
// A native agent's helper is admitted on every presence renewal and on every
// Messages call. The full admission reads the registration store twice under
// the directory lock, the agent image verdict and the person's answer. The
// directory keeps the last allowing admission of one process occurrence and
// reuses it while no change committed in the runtime can alter it.
//
// The admission generation counts those changes. Every runtime writer of
// descriptors.json, self-registered.json and the applications@3 index bumps it
// inside its directory critical section (withRegistrationLegacyEditLocked,
// persistLocked, persistUnconfirmedAtDescriptorLocked, the @3 persistLocked,
// publishMessageLegacyLocked, removeMessageLegacyLocked and
// removeSelfRegistered); a committed rights edit bumps it through
// OnChangeChecked; and the asks Book follower bumps it for each committed
// removal of a question. A bump clears the memo and requests the native inbox
// enrollment recheck. A full admission stores its verdict only when the
// generation it read before its first input still holds under its final lock.
// A reuse reads the Book's in-process change log after the follower's cursor,
// so a removal the follower has not reached yet refuses the reuse; without a
// follower it reads the person answer again. A reuse also needs the image
// verdict's folder watch unchanged and that verdict younger than its bound.
//
// agentAdmissionBackstop bounds a reused verdict for changes made outside the
// runtime: OA's files edited by hand or by a serve subcommand in another
// process. Certificate trust keeps the image verdict's own bound
// (applicationAgentImageRecheck).
const agentAdmissionBackstop = 30 * time.Second

// agentAdmissionMemoLimit bounds the retained verdicts.
const agentAdmissionMemoLimit = 256

// agentAdmissionKey names one admission of one process occurrence: the
// application argument, the native account, the fresh program key of the
// call's proven path, and the occurrence sameInboxProcess compares.
type agentAdmissionKey struct {
	application, account, program string
	pid                           int
	start                         int64
	generation                    uint32
}

// agentAdmissionKeyOf is the reuse key of an admission, from the facts the
// per-call peer checks established. A peer without a start-time capture, or
// one marked recycled, has none and runs the full admission on every call.
func agentAdmissionKeyOf(peer *identity.Peer, application, account, program string) (agentAdmissionKey, bool) {
	proc, proof := peer.Process.Get()
	return agentAdmissionOccurrenceKey(proc, proof, application, account, program)
}

func agentAdmissionOccurrenceKey(proc identity.Process, proof identity.Proof, application, account, program string) (agentAdmissionKey, bool) {
	if proof < identity.ProofPID || proc.PID <= 0 || proc.StartTime.IsZero() || proc.Recycled || program == "" {
		return agentAdmissionKey{}, false
	}
	return agentAdmissionKey{application: application, account: account, program: program, pid: proc.PID, start: proc.StartTime.UnixNano(), generation: proc.Generation}, true
}

// agentAdmissionMemo is one retained allowing admission.
type agentAdmissionMemo struct {
	admission applicationAgentAdmission
	// mark is the admitted enrollment's self mark, for the person-answer
	// read a reuse makes when no Book follower runs.
	mark             selfMark
	program, binding string
	// verdict is the image verification this admission used; a reuse
	// without its watch, or past its age, reads the image verdict again.
	verdict    agentImageVerdict
	generation uint64
	at         time.Time
	seq        uint64
}

type agentAdmissions struct {
	mu         sync.Mutex
	generation uint64
	// writes counts the bumps runtime writers commit; the Book follower and
	// rights changes bump generation only. A settling call waits for its
	// own writes (ruling 2026-11-28, agent-admission-reuse, 4).
	writes uint64
	seq        uint64
	entries    map[agentAdmissionKey]agentAdmissionMemo
	// backstop replaces agentAdmissionBackstop, and inboxBackstop
	// nativeInboxEnrollmentBackstop, when positive (tests).
	backstop, inboxBackstop time.Duration
	// full counts full admissions, the reuse path's test hook.
	full atomic.Int64
	// answerRead, when set, runs after a full admission read the person
	// answer and before its final lock (tests).
	answerRead func()
	// book is followed from cursor while following holds: every committed
	// change up to cursor has bumped the generation.
	book      *asks.Book
	cursor    asks.OccurrenceCursor
	following bool
	// follower is the running follower's book; one runs per directory.
	follower *asks.Book
}

func (d *applicationDirectory) agentAdmissionBackstop() time.Duration {
	d.admissions.mu.Lock()
	defer d.admissions.mu.Unlock()
	if d.admissions.backstop > 0 {
		return d.admissions.backstop
	}
	return agentAdmissionBackstop
}

func (d *applicationDirectory) nativeInboxEnrollmentBackstop() time.Duration {
	d.admissions.mu.Lock()
	defer d.admissions.mu.Unlock()
	if d.admissions.inboxBackstop > 0 {
		return d.admissions.inboxBackstop
	}
	return nativeInboxEnrollmentBackstop
}

// agentAdmissionGeneration reads the admission generation.
func (d *applicationDirectory) agentAdmissionGeneration() uint64 {
	d.admissions.mu.Lock()
	defer d.admissions.mu.Unlock()
	return d.admissions.generation
}

// agentAdmissionChanged records a committed change that can alter an
// admission: it clears every retained verdict and requests the native inbox
// enrollment recheck. Writers under the directory lock call it inside that
// critical section. It never blocks.
func (d *applicationDirectory) agentAdmissionChanged() {
	d.admissions.mu.Lock()
	d.admissions.writes++
	d.admissions.mu.Unlock()
	d.agentAdmissionChangedElsewhere()
}

// agentAdmissionChangedElsewhere records a change no settling call commits:
// a Book change the follower read, or a rights edit, whose own path retires
// nothing because admission reads no rights.
func (d *applicationDirectory) agentAdmissionChangedElsewhere() {
	d.admissions.mu.Lock()
	d.admissions.generation++
	d.admissions.entries = nil
	d.admissions.mu.Unlock()
	d.requestNativeInboxEnrollment()
}

// agentAdmissionWrites reads the writer bump count.
func (d *applicationDirectory) agentAdmissionWrites() uint64 {
	d.admissions.mu.Lock()
	defer d.admissions.mu.Unlock()
	return d.admissions.writes
}

// settleAgentAdmissionChange is deferred by the calls that can revoke an
// agent's admission. When a runtime writer bumped during the call, it waits,
// after the call released the directory lock, for the native inbox recheck
// to retire the inboxes the change refuses, within the caller's deadline.
// Book follower and rights bumps never lengthen that wait.
func (d *applicationDirectory) settleAgentAdmissionChange(ctx context.Context) func() {
	start := d.agentAdmissionWrites()
	return func() {
		if d.agentAdmissionWrites() != start {
			if err := d.awaitNativeInboxEnrollment(ctx); err != nil && ctx.Err() == nil {
				runtimeDiagnostic(logstore.LevelWarn, "agent enrollment: inbox recheck after a change: "+err.Error())
			}
		}
	}
}

func (d *applicationDirectory) lookupAgentAdmission(key agentAdmissionKey, now time.Time) (agentAdmissionMemo, bool) {
	backstop := d.agentAdmissionBackstop()
	d.admissions.mu.Lock()
	defer d.admissions.mu.Unlock()
	m, ok := d.admissions.entries[key]
	if !ok || m.generation != d.admissions.generation || now.Before(m.at) || now.Sub(m.at) >= backstop {
		return agentAdmissionMemo{}, false
	}
	return m, true
}

// storeAgentAdmission retains m under key when the generation still equals
// the one the full admission read before its first input.
func (d *applicationDirectory) storeAgentAdmission(key agentAdmissionKey, m agentAdmissionMemo, generation uint64) {
	backstop := d.agentAdmissionBackstop()
	d.admissions.mu.Lock()
	defer d.admissions.mu.Unlock()
	a := &d.admissions
	if a.generation != generation {
		return
	}
	if a.entries == nil {
		a.entries = map[agentAdmissionKey]agentAdmissionMemo{}
	}
	if _, exists := a.entries[key]; !exists && len(a.entries) >= agentAdmissionMemoLimit {
		var oldest agentAdmissionKey
		var oldestAt time.Time
		found := false
		for k, e := range a.entries {
			if m.at.Sub(e.at) >= backstop || e.generation != a.generation {
				delete(a.entries, k)
				continue
			}
			if !found || e.at.Before(oldestAt) {
				oldest, oldestAt, found = k, e.at, true
			}
		}
		if len(a.entries) >= agentAdmissionMemoLimit && found {
			delete(a.entries, oldest)
		}
	}
	a.seq++
	m.generation, m.seq = generation, a.seq
	a.entries[key] = m
}

// agentAdmissionBookCurrent reports that no committed Book change since the
// memo was stored can have removed its person answer. With the follower
// running, the Book's in-process change log after the follower's cursor
// answers it; otherwise the record is read again.
func (d *applicationDirectory) agentAdmissionBookCurrent(m agentAdmissionMemo) bool {
	d.admissions.mu.Lock()
	book, cursor, following := d.admissions.book, d.admissions.cursor, d.admissions.following
	d.admissions.mu.Unlock()
	if following && book != nil {
		changes, _, err := book.ChangesAfter(cursor, agentAdmissionBookScan, agentAdmissionBookKind)
		if err != nil || len(changes) >= agentAdmissionBookScan {
			return false
		}
		for _, c := range changes {
			if agentAdmissionBookChange(c) {
				return false
			}
		}
		return true
	}
	if d.agentQuestions == nil || m.mark.Question == "" {
		return false
	}
	record, found, err := d.agentQuestions.a.book.ApplicationRecord(m.mark.Question)
	return err == nil && found && record.ID == m.mark.Question && agentPersonAnswer(m.mark, record)
}

const agentAdmissionBookScan = 64

// An agent's person answer is a question occurrence.
func agentAdmissionBookKind(kind asks.OccurrenceKind) bool {
	return kind == askswire.OccurrenceKindQuestion
}

// agentAdmissionBookChange reports a change that can end an answered
// question: its removal, whatever the Book calls it. An answered question
// keeps its answer (a different answer is a conflict), so a question raised,
// answered or enforced leaves every retained answer as it was.
func agentAdmissionBookChange(c asks.OccurrenceChange) bool {
	switch c.State {
	case "pending", "answered", "enforced":
		return false
	}
	return true
}

// startAgentAdmissionBookFollow starts the Book follower unless one runs.
func (d *applicationDirectory) startAgentAdmissionBookFollow(ctx context.Context, book *asks.Book) {
	d.admissions.mu.Lock()
	defer d.admissions.mu.Unlock()
	if d.admissions.follower != nil {
		return
	}
	d.admissions.follower = book
	go d.followAgentAdmissionBook(ctx, book)
}

// followAgentAdmissionBook bumps the admission generation for every committed
// Book change that can remove a person answer, waiting on the Book's change
// gate. It runs until ctx ends. While it cannot follow, a reuse reads the
// person answer again.
func (d *applicationDirectory) followAgentAdmissionBook(ctx context.Context, book *asks.Book) {
	defer func() {
		d.admissions.mu.Lock()
		d.admissions.following, d.admissions.follower = false, nil
		d.admissions.mu.Unlock()
	}()
	for ctx.Err() == nil {
		_, head, err := book.ChangesAfter(asks.OccurrenceCursor{}, 0, func(asks.OccurrenceKind) bool { return false })
		if err != nil {
			runtimeDiagnostic(logstore.LevelWarn, "agent enrollment: asks change log unreadable; reuse rereads answers: "+err.Error())
			if !sleepContext(ctx, time.Second) {
				return
			}
			continue
		}
		// Everything before head is in the state a later admission reads.
		d.agentAdmissionChangedElsewhere()
		d.admissions.mu.Lock()
		d.admissions.book, d.admissions.cursor, d.admissions.following = book, head, true
		d.admissions.mu.Unlock()
		cursor := head
		// This in-process follower has no caller budget: its wait ends on a
		// Book change or ctx, never on a clock.
		follow := watch.WithParkedWait(ctx, time.Time{})
		for ctx.Err() == nil {
			outcome, err := book.ChangeGate().Wait(follow, watch.MaxWait, watch.Probe{
				Read: func() (bool, error) {
					for {
						changes, next, err := book.ChangesAfter(cursor, 4096, agentAdmissionBookKind)
						if err != nil {
							return false, err
						}
						for _, c := range changes {
							if agentAdmissionBookChange(c) {
								d.agentAdmissionChangedElsewhere()
								break
							}
						}
						cursor = next
						d.admissions.mu.Lock()
						d.admissions.cursor = next
						d.admissions.mu.Unlock()
						if len(changes) < 4096 {
							return false, nil
						}
					}
				},
				Recheck: func() error { return nil },
			})
			if err != nil || outcome == watch.Busy || outcome == watch.Failed {
				if err != nil && ctx.Err() == nil {
					runtimeDiagnostic(logstore.LevelWarn, "agent enrollment: asks change log follow restarts: "+err.Error())
				}
				d.admissions.mu.Lock()
				d.admissions.following = false
				d.admissions.mu.Unlock()
				if outcome == watch.Failed || !sleepContext(ctx, time.Second) {
					return
				}
				break
			}
		}
	}
}

// reuseAgentAdmission admits key from its retained verdict. handled false
// sends the caller to the full admission.
func (d *applicationDirectory) reuseAgentAdmission(ctx context.Context, key agentAdmissionKey, capture *applicationAgentAdmission, consume func() error, lock func(context.Context) error) (handled, allowed bool, err error) {
	m, found := d.lookupAgentAdmission(key, d.now())
	if !found || !d.agentAdmissionBookCurrent(m) {
		return false, false, nil
	}
	if m.verdict.watch == nil || !d.now().Before(m.verdict.at.Add(applicationAgentImageRecheck)) {
		// The image verdict is read as the full admission reads it, and
		// its failure answers the same way.
		image, err := d.admittedAgentImage(ctx, m.program, m.binding)
		if errors.Is(err, errApplicationAgentSharedGateway) {
			return true, false, nil
		}
		if err != nil {
			return true, false, err
		}
		// A helper rewritten in place keeps its key; on systems that
		// check bytes its enrolled hash decides (p-1 ruling, 2026-12-05).
		if image.Key != m.admission.Image.Key || !agentImageBytesMatch(m.mark, image) {
			return false, false, nil
		}
	}
	if err := lock(ctx); err != nil {
		return true, false, err
	}
	current, found := d.lookupAgentAdmission(key, d.now())
	if !found || current.seq != m.seq || m.verdict.watch.changed() {
		d.unlock()
		return false, false, nil
	}
	if capture != nil {
		*capture = m.admission
	}
	if consume != nil {
		err = consume()
	}
	d.unlock()
	if err != nil {
		return true, false, err
	}
	return true, true, nil
}
