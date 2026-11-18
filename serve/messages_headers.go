package main

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"time"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	identity "github.com/openabstractions/abstraction-identity"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	watch "github.com/openabstractions/abstraction-watch/go"
)

type messageObserver struct {
	r   *messagesReceiver
	pin interface {
		nativeInboxPeerCapture
		Close() error
	}
	actor     messageActor
	subject   rights.Subject
	process   identity.Process
	admission applicationAgentAdmission
	// holder is the app whose chat this process holds as its moved helper;
	// the observer is then judged as that chat's holder.
	holder string
	// nextHeaderChange is the earliest timed change in the current snapshot.
	nextHeaderChange time.Time
	// programs is the record of program files the latest read took
	// (identity.WithCallPrograms); the recheck that confirms that read
	// before it is answered decides on the same readings.
	programs context.Context
	// discovery is this observation's one read of each agent's discovered
	// conversations: a listing's two snapshots see the same ones, so a
	// refresh that lands between them never turns the listing into a gap.
	// noDiscovery lists open and retained conversations only.
	discovery   map[string][]applicationAttachSession
	warmed      bool
	noDiscovery bool
	// Receipt titles reuse current snapshots only; they never warm discovery.
	titleApplication string
	// discoverable names the agents this sender may message; discovery
	// runs for no other agent.
	discoverable map[string]bool
	// agents are the enrolled agent applications the latest snapshot found
	// this caller may message now or may ask the person to message.
	agents []msg.AgentApplication
}

// discovered returns the agent's discovered conversations once per
// observation. After the listing's one shared wait it reads the current
// snapshot without waiting again.
func (o *messageObserver) discovered(application string) []applicationAttachSession {
	if o.noDiscovery || application == "" || o.discoverable != nil && !o.discoverable[application] {
		return nil
	}
	if sessions, ok := o.discovery[application]; ok {
		return sessions
	}
	if o.discovery == nil {
		o.discovery = map[string][]applicationAttachSession{}
	}
	d := o.r.host.directory
	var sessions []applicationAttachSession
	if o.titleApplication != "" {
		if d.messageAttachCurrent != nil {
			sessions = d.messageAttachValid(d.messageAttachCurrent(application))
		}
	} else if o.warmed && d.messageAttachCurrent != nil {
		sessions = d.messageAttachValid(d.messageAttachCurrent(application))
	} else {
		sessions = d.messageAttachSessionsFor(o.r.ctx, application)
	}
	o.discovery[application] = sessions
	return sessions
}

// An unavailable observation supplies no authority conclusion. A forbidden
// observation records affirmative loss of the captured native admission.
type messageObservationError struct {
	outcome msg.Outcome
	cause   error
}

func (e *messageObservationError) Error() string { return e.cause.Error() }
func (e *messageObservationError) Unwrap() error { return e.cause }

func messageObservationFailure(err error) msg.Outcome {
	var observation *messageObservationError
	if errors.As(err, &observation) {
		return observation.outcome
	}
	return msg.OutcomeUnavailable
}

func messageNativeInspectionUncertain(err error) bool {
	var inspection *nativeInboxInspectionError
	return errors.As(err, &inspection) || errors.Is(err, errNativeInboxEvidenceExpired)
}

func (r *messagesReceiver) messageObserver(contextName string) (*messageObserver, msg.Outcome) {
	if r.call == nil || r.host == nil || r.host.directory == nil {
		return nil, msg.OutcomeForbidden
	}
	pin, err := r.call.RetainProcess()
	if err != nil {
		if messageNativeInspectionUncertain(nativeInboxInspectionFailure(err)) {
			return nil, msg.OutcomeUnavailable
		}
		return nil, msg.OutcomeForbidden
	}
	peer, subject, _, process, err := nativeInboxPeer(pin, r.host.directory.now())
	if err != nil || subject.Account != r.host.directory.owner {
		pin.Close()
		if messageNativeInspectionUncertain(err) {
			return nil, msg.OutcomeUnavailable
		}
		return nil, msg.OutcomeForbidden
	}
	admission, allowed, err := r.host.directory.captureApplicationAgent(r.ctx, peer, "")
	holder := ""
	if err == nil && !allowed && contextName != "" {
		if holder = r.host.directory.movedHelperChatApplication(r.ctx, process, contextName); holder != "" {
			admission, allowed, err = r.host.directory.captureChatHolder(r.ctx, peer, holder)
		}
	}
	if err != nil {
		pin.Close()
		return nil, msg.OutcomeUnavailable
	}
	if !allowed {
		pin.Close()
		return nil, msg.OutcomeForbidden
	}
	return &messageObserver{r: r, pin: pin, subject: subject, process: process, admission: admission, holder: holder, actor: messageActor{Account: subject.Account, Program: admission.Image.Program, ObservedProgram: subject.Program, Application: admission.Enrollment.Application, Context: contextName}}, msg.OutcomePage
}

// movedHelperChatApplication is the app of the chat contextName that process
// holds as a live moved helper, or "".
func (d *applicationDirectory) movedHelperChatApplication(ctx context.Context, process identity.Process, contextName string) string {
	if !d.lockRead(ctx) {
		return ""
	}
	defer d.mu.RUnlock()
	if d.nativeInboxes == nil || d.movedHelperLocked(process) == nil {
		return ""
	}
	for _, row := range d.nativeInboxes.rows {
		if row.context == contextName && sameInboxProcess(row.process, process) {
			if h := d.movedHelperLocked(row.process); h != nil && h.application == row.application {
				return row.application
			}
		}
	}
	return ""
}

func (o *messageObserver) check() error {
	unavailable := func(err error) error { return &messageObservationError{outcome: msg.OutcomeUnavailable, cause: err} }
	forbidden := func(err error) error { return &messageObservationError{outcome: msg.OutcomeForbidden, cause: err} }
	d := o.r.host.directory
	if !d.lockRead(o.r.ctx) {
		return unavailable(o.r.ctx.Err())
	}
	closed := d.nativeInboxesClosed
	var capture nativeInboxPeerCapture = o.pin
	if d.heldProcessLocked(o.actor.Account, o.process) {
		// A Hold keeps this observer's own process: its capture's evidence
		// age does not end the observation while held.
		capture = heldNativeInboxCapture{o.pin}
	}
	d.mu.RUnlock()
	if closed {
		return unavailable(errors.New("messages: native receiver closed"))
	}
	peer, subject, _, _, err := inspectNativeInboxPeer(capture, o.r.host.directory.now())
	if err != nil || subject.Account != o.actor.Account {
		if messageNativeInspectionUncertain(err) {
			return unavailable(err)
		}
		return forbidden(errors.New("messages: observer native occurrence ended"))
	}
	var info applicationAgentAdmission
	var allowed bool
	if o.holder != "" {
		info, allowed, err = o.r.host.directory.captureChatHolder(o.r.ctx, peer, o.holder)
	} else {
		info, allowed, err = o.r.host.directory.captureApplicationAgent(o.r.ctx, peer, "")
	}
	if err != nil {
		return unavailable(err)
	}
	if !allowed || !sameNativeInboxAdmission(o.admission, info) || info.Image.Program != o.actor.Program {
		return forbidden(errors.New("messages: observer enrollment changed"))
	}
	if err := o.r.ctx.Err(); err != nil {
		return unavailable(err)
	}
	return nil
}

func messageEmptyPage(outcome msg.Outcome) msg.Page {
	return msg.Page{Outcome: outcome, Messages: []msg.Message{}, Headers: []msg.Header{}}
}

// Native incoming queue eligibility has one owner. Callers establish current
// permission, exact receiving context, non-held state and unacknowledged record.
func messageWakeHints(h msg.Header, observed int64) (pending, reply int64) {
	if h.Refused || h.ExpiresUnixMs <= observed {
		return
	}
	switch h.Kind {
	case msg.KindQuestion:
		if h.TaskState != nil && *h.TaskState == msg.TaskStateSubmitted && h.AnswerByUnixMs > observed {
			pending = h.ExpiresUnixMs
			if h.AnswerByUnixMs < pending {
				pending = h.AnswerByUnixMs
			}
		}
	case msg.KindNote:
		// Architect ruling B (2026-11-08): an unacknowledged note wakes an idle
		// chat under the question eligibility. Its text stays a peer request.
		pending = h.ExpiresUnixMs
	case msg.KindReply:
		reply = h.ExpiresUnixMs
	}
	return
}

func (r *messagesReceiver) headersWait(contextName, revision string, waitMs int64) msg.Page {
	if !applicationContextName.MatchString(contextName) || len(revision) > 128 || waitMs < 0 || waitMs > 30000 {
		return messageEmptyPage(msg.OutcomeInvalid)
	}
	if r.host == nil || r.host.messages == nil || r.host.messageRights == nil {
		return messageEmptyPage(msg.OutcomeUnavailable)
	}
	observer, outcome := r.messageObserver(contextName)
	if observer == nil {
		return messageEmptyPage(outcome)
	}
	return r.waitOnHeaders(observer, revision, time.Duration(waitMs)*time.Millisecond)
}

// waitOnHeaders consumes the observer and its retained native binding.
func (r *messagesReceiver) waitOnHeaders(observer *messageObserver, revision string, wait time.Duration) msg.Page {
	defer observer.pin.Close()
	store := r.host.messages
	page := messageEmptyPage(msg.OutcomeUnavailable)
	var selected string
	var stopWatching func()
	defer func() {
		if stopWatching != nil {
			stopWatching()
		}
	}()
	var watchErr error
	waiting, endWait := r.host.directory.nativeWaitContext(r.ctx)
	defer endWait()
	var evidenceUntil time.Time
	if _, parked := watch.ParkedWaitBudget(waiting, wait); parked {
		evidenceUntil = observer.pin.EvidenceValidUntil()
	}
	waitOutcome, err := store.gate.Wait(waiting, wait, watch.Probe{
		Read: func() (bool, error) {
			observer.programs = identity.WithCallPrograms(r.ctx)
			next, e := observer.headerSnapshot()
			if e != nil {
				return false, e
			}
			page = next
			selected = next.Revision
			return selected != revision, nil
		},
		Recheck: func() error {
			if watchErr != nil {
				return watchErr
			}
			if selected == revision {
				// Nothing to answer: the caller's authority is the only fact
				// to confirm, and the next read sees any change.
				return observer.check()
			}
			current, e := observer.headerSnapshot()
			if e != nil {
				return e
			}
			if current.Revision != selected {
				return errors.New("messages: headers changed before receiving")
			}
			return nil
		},
		Deadline: func() time.Time {
			// Gate calls Deadline after this RPC holds its positive wait slot.
			// Immediate snapshots, zero waits and rejected slots publish no watch.
			if stopWatching == nil && watchErr == nil {
				stopWatching, watchErr = r.watchMessages(observer.actor)
				if watchErr != nil {
					// Failed admission has no watch event to wake this call.
					endWait()
				}
			}
			next := observer.nextHeaderChange
			if !evidenceUntil.IsZero() && (next.IsZero() || evidenceUntil.Before(next)) && !observer.held() {
				// Wake the existing proof check when idle evidence expires.
				// It returns Unavailable without disclosing the old page.
				return evidenceUntil
			}
			return next
		},
	})
	if err != nil || watchErr != nil || r.ctx.Err() != nil || waitOutcome == watch.Busy || waitOutcome == watch.Failed {
		if err != nil && r.ctx.Err() == nil && watchErr == nil {
			return messageEmptyPage(messageObservationFailure(err))
		}
		return messageEmptyPage(msg.OutcomeUnavailable)
	}
	if err := observer.check(); err != nil {
		return messageEmptyPage(messageObservationFailure(err))
	}
	return page
}

// held reports whether a Hold keeps this observer's own process. Every
// answer still passes check, which reads it again.
func (o *messageObserver) held() bool {
	d := o.r.host.directory
	if !d.lockRead(o.r.ctx) {
		return false
	}
	defer d.mu.RUnlock()
	return d.heldProcessLocked(o.actor.Account, o.process)
}

func (o *messageObserver) headerSnapshot() (msg.Page, error) {
	if err := o.check(); err != nil {
		return msg.Page{}, err
	}
	r, store := o.r, o.r.host.messages
	// Fail open: a held message that cannot be settled now stays held.
	if err := r.host.releaseHeldMessages(r.ctx, o.actor.Account, o.actor.Program, o.actor.Context, nil); err != nil {
		r.reportMessageError("held messages", err)
	}
	refs, err := store.headerQueueCandidates(r.ctx, o.actor.Account, o.actor.Program, o.actor.Context)
	if err != nil {
		return msg.Page{}, err
	}
	// The page a Wait answered to this process is read: its next Wait
	// commits it. The count and the wake leave it out, so the count equals
	// what the next Wait returns.
	read := store.readOnNextWait(r.ctx, o.actor.Account, o.actor.Program, o.actor.Context, messageOwnerProcess(o.process))
	// A page another live turn of this chat has seen wakes nobody: the wake
	// is decided from the record when it would be sent.
	seen := store.seenByLiveTurn(r.ctx, o.actor.Account, o.actor.Program, o.actor.Context, func(process string) bool {
		return r.host.directory.chatProcessLive(o.actor.Account, o.actor.Context, process)
	})
	// A wake already covered up to this key, at the message's level, is not
	// offered again. A woken turn's level is the level of the earliest
	// waiting message the chat can hold; a chat whose program keeps its own
	// tools holds full level only.
	wokenFull, wokenReply := store.chatWoken(r.ctx, o.actor.Account, o.actor.Program, o.actor.Context)
	holdsReply := r.host.holdsReplyOnly(r.ctx, o.actor.Application)
	var candidates []messageWakeCandidate
	var reportKeys []string
	var unheld []messageUnheldWake
	levels := messageLevelMemo{}
	offeredTo, binding := messageOwnerProcess(o.process), messageWakeBinding(o.actor)
	headers := map[string]msg.Header{}
	incoming := map[string]bool{}
	var pendingUntil, replyUntil, awaitedReplies int64
	var unread, pendingQuestions, oldestUnreadAt, newestUnreadAt int64
	var wake, oldestWake string
	observed := store.now().UnixMilli()
	var nextHeaderChange int64
	timedChange := func(at int64) {
		if at > observed && (nextHeaderChange == 0 || at < nextHeaderChange) {
			nextHeaderChange = at
		}
	}
	timedHeaderChange := func(h msg.Header, expiry int64) {
		timedChange(expiry)
		if h.Kind == msg.KindQuestion && h.TaskState != nil && !messageTerminal(*h.TaskState) {
			timedChange(h.AnswerByUnixMs)
		}
	}
	// One snapshot reads each sender's and receiver's enrollment once, as a
	// body snapshot does. Each listed message and event names the same few
	// agents; reading them per message made one snapshot dozens of enrollment
	// reads, each under the directory lock.
	pass := newMessageProgressPass()
	if o.programs != nil {
		pass.parent, pass.calls = r.ctx, o.programs
	}
	for _, ref := range refs {
		record, err := store.readRecord(r.ctx, ref.Key)
		if err != nil {
			return msg.Page{}, err
		}
		if record == nil || record.Token != ref.Token {
			return msg.Page{}, errors.New("messages: headers lost canonical acceptance")
		}
		if record.ExpiresUnixMs <= store.now().UnixMilli() || record.Acked || record.Alias || read[messagePointerIdentity(ref)] {
			continue
		}
		state, err := store.currentState(r.ctx, ref.Key, record)
		if err != nil {
			return msg.Page{}, err
		}
		visible, err := o.headerPermitted(ref.Key, record, false, pass)
		if err != nil {
			return msg.Page{}, err
		}
		if !visible {
			continue
		}
		state, err = store.currentState(r.ctx, ref.Key, record)
		if err != nil {
			return msg.Page{}, err
		}
		view, err := messageRecordView(record, state)
		if err != nil {
			return msg.Page{}, err
		}
		if state.Refused {
			continue
		}
		unread++
		if oldestUnreadAt == 0 || record.AcceptedAt < oldestUnreadAt {
			oldestUnreadAt = record.AcceptedAt
		}
		// A closed chat compares the newest incoming acceptance with its last
		// activity: one fresh question wakes it beside an older unread note.
		newestUnreadAt = max(newestUnreadAt, record.AcceptedAt)
		headers[view.Header.MessageID] = view.Header
		incoming[view.Header.MessageID] = true
		timedHeaderChange(view.Header, record.ExpiresUnixMs)
		// Only authorized, unacknowledged incoming queue records contribute.
		// Compute before the bounded header projection; state events stay quiet.
		h := view.Header
		if state.Held {
			continue
		}
		pending, reply := messageWakeHints(h, observed)
		if pending > 0 && h.Kind == msg.KindQuestion {
			pendingQuestions++
		}
		// A message at the hop limit stays unread and keeps its expiry hint;
		// it projects no wake, so no adapter reserves a pointer for it. A
		// shown mark an earlier runtime wrote still suppresses its wake.
		shown := store.wakeShown(r.ctx, messageWakeBinding(o.actor), ref.Key, record.Token)
		if (pending > 0 || reply > 0) && messageChainWakes(record) && !shown && !seen[messagePointerIdentity(ref)] {
			key, err := store.wakeForRecord(r.ctx, o.actor, ref.Key, record)
			if err != nil {
				return msg.Page{}, err
			}
			full := levels.of(r.ctx, r.host, record, o.actor)
			switch {
			case !full && !holdsReply:
				// It starts no turn here and waits for a turn OA did not
				// start, or for the person's Allow.
				if key > wokenReply {
					unheld = append(unheld, messageUnheldWake{key: key, message: ref.Key, record: record})
				}
			case key > wokenFull && full || key > wokenReply && !full:
				candidates = append(candidates, messageWakeCandidate{key: key, at: record.AcceptedAt, full: full,
					awaited: reply > 0 && store.awaitedReply(r.ctx, o.actor, ref.Key, record, h.ReplyTo, observed)})
			}
		}
		if pending > pendingUntil {
			pendingUntil = pending
		}
		if reply > replyUntil {
			replyUntil = reply
		}
	}
	events, err := store.messageEventCandidatesLimit(r.ctx, o.actor, store.stateEventCheckFor(o.actor), messageActorEventLimit)
	if err != nil {
		return msg.Page{}, err
	}
	for _, ref := range events {
		if ref.DeliveryReport != "" {
			if read[messagePointerIdentity(messageEventPointer(ref))] {
				continue
			}
			header, err := decodeRetainedMessageHeader([]byte(ref.DeliveryReport))
			if err != nil {
				return msg.Page{}, err
			}
			headers[ref.Change] = *header
			timedChange(ref.ExpiresUnixMs)
			unread++
			// An undelivered report wakes its sender until its live body page
			// holds it. An answer notice wakes the chat that asked the same way.
			if messageReportWakes(header) && !store.noticeOnLivePage(r.ctx, o.actor, ref) {
				key, err := store.wakeForNotice(r.ctx, o.actor, ref)
				if err != nil {
					return msg.Page{}, err
				}
				reportKeys = append(reportKeys, key)
			}
			if oldestUnreadAt == 0 || ref.AcceptedAt > 0 && ref.AcceptedAt < oldestUnreadAt {
				oldestUnreadAt = ref.AcceptedAt
			}
			continue
		}
		record, err := store.readRecord(r.ctx, ref.Key)
		if err != nil {
			return msg.Page{}, err
		}
		if record == nil || record.Token != ref.Token {
			return msg.Page{}, errors.New("messages: headers lost canonical event")
		}
		if record.ExpiresUnixMs <= store.now().UnixMilli() {
			continue
		}
		visible, err := o.headerPermitted(ref.Key, record, true, pass)
		if err != nil {
			return msg.Page{}, err
		}
		if !visible {
			continue
		}
		state, err := store.currentState(r.ctx, ref.Key, record)
		if err != nil {
			return msg.Page{}, err
		}
		view, err := messageRecordView(record, state)
		if err != nil {
			return msg.Page{}, err
		}
		headers[view.Header.MessageID] = view.Header
		timedHeaderChange(view.Header, min(ref.ExpiresUnixMs, record.ExpiresUnixMs))
		mine, err := store.inboxProgramCounts(r.ctx, o.actor.Account, o.actor.Program, o.actor.Context, record.Receiver)
		if err != nil {
			return msg.Page{}, err
		}
		if mine {
			incoming[view.Header.MessageID] = true
		}
	}
	rows := make([]msg.Header, 0, len(headers))
	for _, header := range headers {
		rows = append(rows, header)
	}
	sort.Slice(rows, func(i, j int) bool {
		priority := func(h msg.Header) int {
			if incoming[h.MessageID] {
				if h.Kind == msg.KindQuestion && h.TaskState != nil && *h.TaskState == msg.TaskStateSubmitted {
					return 0
				}
				return 1
			}
			return 2
		}
		if a, b := priority(rows[i]), priority(rows[j]); a != b {
			return a < b
		}
		if rows[i].MessageID == rows[j].MessageID {
			return rows[i].Delivery == nil && rows[j].Delivery != nil
		}
		return rows[i].MessageID < rows[j].MessageID
	})
	reports, ordinary := []msg.Header{}, []msg.Header{}
	for _, h := range rows {
		if h.Delivery != nil || !incoming[h.MessageID] {
			reports = append(reports, h)
		} else {
			ordinary = append(ordinary, h)
		}
	}
	level, wakeKeys, awaitedKeys := messageWakeLevel(candidates, reportKeys, wokenFull, wokenReply)
	// The wake keys are offered together, so the answer does not depend
	// on the order of the records.
	if r.host.directory.personTurns.running(o.actor.Application, o.actor.Context) {
		wake, oldestWake = store.wakeOffers.peek(wakeKeys)
	} else {
		wake, oldestWake = store.wakeOffers.offer(binding, offeredTo, wakeKeys, store.now())
		if wake != "" {
			// The chat's next read is the woken turn's, at the offered level.
			store.turnLevels.offer(binding, wake, level, store.now())
		}
		r.host.askUnheldWakes(r.ctx, o.actor, unheld)
	}
	if wake != "" {
		awaitedReplies = awaitedKeys
	}
	rows = make([]msg.Header, 0, len(headers))
	for i := 0; i < len(ordinary) || i < len(reports); i++ {
		if i < len(ordinary) {
			rows = append(rows, ordinary[i])
		}
		if i < len(reports) {
			rows = append(rows, reports[i])
		}
	}
	raw, err := json.Marshal(struct {
		Epoch, Account, Program, Context, Image string
		Headers                                 []msg.Header
		PendingUntilUnixMs                      int64 `json:"PendingUntil"`
		ReplyUntilUnixMs                        int64 `json:"ReplyUntil"`
		Wake, OldestWake                        string
		Unread                                  int64
		PendingQuestions, AwaitedReplies        int64
		OldestUnreadUnixMs                      int64 `json:"OldestUnreadAt"`
	}{r.host.directory.epoch, o.actor.Account, o.actor.Program, o.actor.Context, o.admission.Image.Key, rows, pendingUntil, replyUntil, wake, oldestWake, unread, pendingQuestions, awaitedReplies, oldestUnreadAt})
	if err != nil {
		return msg.Page{}, err
	}
	if len(rows) > 50 {
		rows = rows[:50]
	}
	page := messageEmptyPage(msg.OutcomePage)
	page.Revision = messageDigest(string(raw))
	page.Headers = rows
	page.PendingUntilUnixMs, page.ReplyUntilUnixMs = pendingUntil, replyUntil
	page.Wake, page.OldestWake = wake, oldestWake
	page.Unread, page.PendingQuestions, page.AwaitedReplies = new(unread), new(pendingQuestions), new(awaitedReplies)
	if unread > 0 {
		page.OldestUnreadUnixMs = new(oldestUnreadAt)
	}
	if newestUnreadAt > 0 {
		page.NewestUnreadUnixMs = new(newestUnreadAt)
	}
	o.nextHeaderChange = time.Time{}
	if nextHeaderChange != 0 {
		o.nextHeaderChange = time.UnixMilli(nextHeaderChange)
	}
	return page, nil
}

func (o *messageObserver) headerPermitted(key string, record *messageRecord, outgoing bool, pass *messageProgressPass) (bool, error) {
	r := o.r
	request, err := decodeRetainedMessageRequest(record.Spec)
	if err != nil {
		return false, err
	}
	if record.Actor.Account != o.actor.Account {
		return false, errors.New("messages: headers account mismatch")
	}
	if outgoing {
		receiver, e := r.host.messages.messageEventReceiverFor(r.ctx, record, o.actor)
		if e != nil {
			return false, e
		}
		// The source already owns this request. Its canonical OA refusal or
		// completion remains observable after pair consent is revoked.
		if !receiver || record.Acked {
			return true, nil
		}
	} else {
		if request.Context != o.actor.Context {
			return false, errors.New("messages: incoming header scope mismatch")
		}
		incoming, err := r.host.messages.inboxProgramCounts(r.ctx, o.actor.Account, o.actor.Program, o.actor.Context, record.Receiver)
		if err != nil {
			return false, err
		}
		if !incoming {
			return false, errors.New("messages: incoming header scope mismatch")
		}
	}
	state, permitted, err := r.host.reconcileForRead(r.ctx, key, record, pass)
	return permitted && !state.Held && !state.Refused, err
}
