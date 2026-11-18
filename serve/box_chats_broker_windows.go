//go:build windows

package main

import (
	"context"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"log"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	legacy "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	messageswire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	"github.com/openabstractions/abstraction-provider-kit/go/box"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

const boxChatMessageFrame = 1 << 20

type boxChatCaller struct {
	app     boxChatsApp
	entry   box.Entry
	account string
	session string
	proc    identity.Process
	pin     *identity.Binding
}

func (a boxChatCaller) same(b boxChatCaller) bool {
	return a.app.same(b.app) && a.entry == b.entry && a.account == b.account && a.session == b.session && sameInboxProcess(a.proc, b.proc)
}

type boxChatsBox struct {
	caller boxChatCaller
	// boxOwnTried is set once this box's refused retain refreshed box-own.
	boxOwnTried atomic.Bool
	mu          sync.Mutex
	closed      bool
	// image holds the exact root file verified under its native root proof.
	image     *oasetup.HeldApplicationManifest
	proof     keptBox
	messaging *boxChatHelpers
	rosterMu  sync.Mutex
	// provedAt is when a proof of the box last succeeded, a call's or the
	// periodic check's, in Unix nanoseconds.
	provedAt atomic.Int64
}

type boxChatsBroker struct {
	ctx       context.Context
	root      string
	state     string
	directory *applicationDirectory
	store     *messageStore
	output    *boxChatHelperOutput
	mu        sync.Mutex
	boxes     map[string]*boxChatsBox
	receipts  map[boxChatOccurrence]*boxChatHelperReceipt
	changed   chan struct{}
}

type boxChatOccurrence struct {
	pid     int
	started int64
}

type boxChatHelperReceipt struct {
	box    *boxChatsBox
	helper *boxChatHelper
	job    *boxChatHelperJob
	image  applicationAgentImage
	// ended is guarded by the broker lock. Keep the exact tombstone past
	// in-flight inbox calls so a stale boxed peer never becomes unboxed.
	ended time.Time
}

// boxChatsStarts run once, in the background, when the runtime starts
// serving box chats.
var boxChatsStarts []func(options runtimeFlags)

func resolveBoxChats(app string) (boxChatsApp, bool) { return genericBoxChats(app) }

func listenRuntimeBoxChats(parent context.Context, options runtimeFlags, applications *applicationsHost) (func() error, error) {
	if applications == nil || applications.messages == nil {
		return func() error { return nil }, nil
	}
	runtimeEndpoint, err := runtimeEndpointName(options)
	if err != nil {
		return nil, err
	}
	root, err := boxRoot(options.stateDir)
	if err != nil {
		return nil, err
	}
	self, err := identity.Self()
	if err != nil {
		return nil, err
	}
	program, err := os.Executable()
	if err != nil {
		return nil, err
	}
	chats, err := listen.ListenFramed(boxChatsEndpoint(runtimeEndpoint), listen.Program)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(parent)
	machine := client.NewVerified(runtimeEndpoint, listen.ServerExpectation{
		Principal: self, Program: program,
	})
	broker := &boxChatsBroker{ctx: ctx, root: root, state: filepath.Dir(applications.directory.dir),
		directory: applications.directory, store: applications.messages, output: newBoxChatHelperOutput(ctx, machine),
		boxes: make(map[string]*boxChatsBox), receipts: make(map[boxChatOccurrence]*boxChatHelperReceipt),
		changed: make(chan struct{}, 1)}
	claim := boxChatClaimFunc(broker.helperClaim)
	broker.directory.boxChatClaim.Store(&claim)
	var workers sync.WaitGroup
	slots := listen.NewCallAdmission(boxChatHelperLimit + 8)
	var ends []<-chan struct{}
	var closers []func() error
	stop := func() error {
		cancel()
		err := chats.Close()
		for _, close := range closers {
			if closeErr := close(); err == nil {
				err = closeErr
			}
		}
		for _, end := range ends {
			<-end
		}
		workers.Wait()
		broker.directory.boxChatClaim.CompareAndSwap(&claim, nil)
		return err
	}
	ends = append(ends, broker.serve(listen.Sessions(chats, listen.SessionOptions{MaxSessions: 8, PlainFrames: true}), slots, &workers, resolveBoxChats,
		func(ctx context.Context, caller boxChatCaller, frame []byte) ([]byte, error) {
			dispatcher := &messageswire.BoxChatsDispatcher{HandlerFor: func(ctx context.Context) messageswire.BoxChats {
				return boxChatsHandler{broker: broker, caller: caller, ctx: ctx}
			}}
			return dispatcher.ExchangeFrameContext(ctx, frame)
		}))
	// Each start runs beside the listener: a slow cleanup never holds the
	// runtime's readiness, and stop waits for it.
	for _, start := range boxChatsStarts {
		workers.Add(1)
		go func() {
			defer workers.Done()
			start(options)
		}()
	}
	watcher := make(chan struct{})
	go func() {
		defer close(watcher)
		broker.watch(nil)
	}()
	return func() error {
		err := stop()
		<-watcher
		return err
	}, nil
}

// serve accepts boxed callers on l. resolve names the apps whose boxes l
// serves; exchange answers one frame for a proven caller.
func (b *boxChatsBroker) serve(l listen.Listener, slots listen.CallAdmission, workers *sync.WaitGroup,
	resolve func(string) (boxChatsApp, bool), exchange func(context.Context, boxChatCaller, []byte) ([]byte, error)) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			release, admitted := slots.Take(conn)
			if !admitted {
				continue
			}
			workers.Add(1)
			go func() {
				defer workers.Done()
				defer release()
				bounded, end := context.WithCancel(b.ctx)
				defer end()
				call, err := listen.ReceiveFramed(bounded, conn, listen.Program, boxChatMessageFrame)
				if err != nil {
					return
				}
				defer call.Close()
				caller, err := b.caller(call, resolve)
				if err != nil {
					return
				}
				defer caller.pin.Close()
				frame, err := exchange(call.WaitContext(), caller, call.Frame)
				if err == nil {
					_ = replyLogged(call.WaitContext(), call, frame)
				}
			}()
		}
	}()
	return done
}

// caller derives the box only from a native peer with an AppContainer SID
// and admitting job (BoxSubjectOf). WithJobRoot independently proves the
// exact current job when a method checks the kept root.
func (b *boxChatsBroker) caller(call *listen.FramedCall, resolve func(string) (boxChatsApp, bool)) (boxChatCaller, error) {
	pin, err := call.RetainProcess()
	if err != nil {
		return boxChatCaller{}, err
	}
	caller, err := b.callerPin(pin, resolve)
	if err != nil {
		pin.Close()
	}
	return caller, err
}

func (b *boxChatsBroker) callerPin(pin *identity.Binding, resolve func(string) (boxChatsApp, bool)) (boxChatCaller, error) {
	p, subject, session, proc, err := nativeInboxPeer(pin, time.Now())
	if err != nil || subject.Account != b.directory.owner || proc.StartTime.IsZero() {
		return boxChatCaller{}, errPresenceCallerRefused
	}
	scope, ok := identity.BoxSubjectOf(p)
	app, workspace, exact := identity.ParseBoxSubject(scope)
	user, proofErr := p.User.AtLeast(identity.ProofKernel)
	if !ok || !exact || proofErr != nil || user.Container.Kind != "appcontainer" {
		return boxChatCaller{}, errPresenceCallerRefused
	}
	chats, served := resolve(app)
	if !served || chats.box != app {
		return boxChatCaller{}, errPresenceCallerRefused
	}
	profile, ok := identity.BoxProfile(app, workspace)
	if !ok || user.Container.ID == "" {
		return boxChatCaller{}, errPresenceCallerRefused
	}
	return boxChatCaller{app: chats, entry: box.Entry{Subject: scope, Profile: profile, SID: user.Container.ID},
		account: subject.Account, session: session, proc: proc, pin: pin}, nil
}

func (b *boxChatsBroker) prove(ctx context.Context, caller boxChatCaller, current *boxChatsBox) (*oasetup.HeldApplicationManifest, keptBox, error) {
	var held *oasetup.HeldApplicationManifest
	var proof keptBox
	err := box.WithJobRoot(b.root, caller.entry, caller.proc, func(root box.JobRoot) error {
		// The native call comes from the exact root occurrence of the box.
		// The root may have children in its job with other images.
		if root.PID != caller.proc.PID || !root.Started.Equal(caller.proc.StartTime) || root.Keep == "" || root.Revision == "" {
			return errKeptBoxImage
		}
		if current != nil {
			current.mu.Lock()
			defer current.mu.Unlock()
			if current.closed {
				return errKeptBoxImage
			}
			if err := current.proof.checkJobRoot(ctx, b.state, current.image, root); err != nil {
				return err
			}
			// Every proof of the box restarts its clock, a call's too. A
			// decision that cannot be obtained must not end a session
			// (RIGHTS-R23), so an unavailable retain decision never ends it.
			current.markProved()
			return nil
		}
		var err error
		held, proof, err = holdKeptBox(ctx, b.state, caller.app.box, root.Program)
		if err != nil {
			return err
		}
		return proof.checkJobRoot(ctx, b.state, held, root)
	})
	if err != nil && held != nil {
		held.Close()
	}
	return held, proof, err
}

func (b *boxChatsBroker) session(c boxChatCaller) *boxChatsBox {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.boxes[c.entry.Subject]
}

func (b *boxChatsBroker) attach(ctx context.Context, c boxChatCaller) (*boxChatsBox, error) {
	entry := b.session(c)
	if entry != nil {
		if !entry.caller.same(c) || entry.messaging.ctx.Err() != nil {
			return nil, errPresenceCallerRefused
		}
		if _, _, err := b.prove(ctx, c, entry); err != nil {
			return nil, errKeptBoxImage
		}
		return entry, nil
	}
	held, proof, err := b.prove(ctx, c, nil)
	if err != nil {
		return nil, errKeptBoxImage
	}
	pin, err := c.pin.RetainProcess()
	if err != nil {
		held.Close()
		return nil, err
	}
	c.pin = pin
	entry = &boxChatsBox{caller: c, image: held, proof: proof}
	entry.markProved()
	entry.messaging = newBoxChatHelpers(b.ctx, b.directory, b.output,
		func(ctx context.Context, job *boxChatHelperJob, image applicationAgentImage, h *boxChatHelper) (func(), error) {
			return b.record(ctx, entry, job, image, h)
		})
	entry.messaging.app = c.app
	entry.messaging.holdOpen = func(ctx context.Context, helper applicationAgentImage, chat string) (func(), error) {
		return b.holdOpen(ctx, entry, helper, chat)
	}
	entry.messaging.checkOpen = func(ctx context.Context, helper *boxChatHelper) error {
		account := entry.caller.account
		if err := b.directory.checkBoxChatHelperEnrollment(ctx, c.app.helper, helper.image); err != nil {
			return err
		}
		return b.store.checkLauncherVendorBinding(ctx, account, helper.image.Program, helper.id, entry.caller.entry.Subject)
	}
	if !b.keepBox(entry) {
		entry.close()
		return nil, identity.ErrNoBinding
	}
	return entry, nil
}

func (b *boxChatsBroker) keepBox(entry *boxChatsBox) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	subject := entry.caller.entry.Subject
	if b.boxes[subject] != nil || len(b.boxes) >= 32 || b.ctx.Err() != nil {
		return false
	}
	b.boxes[subject] = entry
	b.signalChange()
	return true
}

func (b *boxChatsBroker) signalChange() {
	select {
	case b.changed <- struct{}{}:
	default:
	}
}

func (b *boxChatsBroker) authorizeRetain(ctx context.Context, entry *boxChatsBox) error {
	if _, _, err := b.prove(ctx, entry.caller, entry); err != nil {
		return errKeptBoxImage
	}
	switch b.retainDecision(ctx, entry) {
	case legacy.ApplicationOutcomeApplied:
		return nil
	case legacy.ApplicationOutcomeUnavailable:
		return errors.New("box chat retention unavailable")
	default:
		return errPresenceCallerRefused
	}
}

// retainDecision decides the box's right to keep its chats, asking nobody.
func (b *boxChatsBroker) retainDecision(ctx context.Context, entry *boxChatsBox) legacy.ApplicationOutcome {
	subject := rights.Subject{Account: entry.caller.account, Program: entry.caller.entry.Subject}
	checked := context.WithValue(ctx, boxRetainScopeKey{}, subject)
	out := b.directory.authorized(checked, subject, grants.ApplicationMessageRetainAction, "app:"+entry.caller.app.box)
	// A declaration that could not be read before may read now: once per
	// box session, a box whose app is off the list refreshes it, and the
	// decision is made once more if the app joined.
	if out == legacy.ApplicationOutcomeForbidden && entry.boxOwnTried.CompareAndSwap(false, true) && b.directory.refreshBoxOwn(ctx, entry.caller.app.box) {
		out = b.directory.authorized(checked, subject, grants.ApplicationMessageRetainAction, "app:"+entry.caller.app.box)
	}
	return out
}

func (s *boxChatsBox) markProved() { s.provedAt.Store(time.Now().UnixNano()) }

// Open reserves the box's own one retained row and starts its helper with
// this same scope held against any concurrent complete reconciliation.
func (b *boxChatsBroker) holdOpen(ctx context.Context, entry *boxChatsBox, helper applicationAgentImage, chat string) (func(), error) {
	entry.rosterMu.Lock()
	admitted := false
	defer func() {
		if !admitted {
			entry.rosterMu.Unlock()
		}
	}()
	if err := b.authorizeRetain(ctx, entry); err != nil {
		return nil, err
	}
	if _, err := b.store.ensureAdmittedLauncherChatForOpen(ctx, entry.caller.account, helper.Program, entry.caller.entry.Subject, chat, messageChatAdmission{Identity: helper.enrollmentIdentity, KeptMs: helper.enrollmentKeptMs}); err != nil {
		return nil, err
	}
	admitted = true
	return entry.rosterMu.Unlock, nil
}

func (b *boxChatsBroker) retain(ctx context.Context, entry *boxChatsBox, chats []messageswire.BoxChat, complete bool) (int64, int64, error) {
	entry.rosterMu.Lock()
	defer entry.rosterMu.Unlock()
	if err := b.authorizeRetain(ctx, entry); err != nil {
		return 0, 0, err
	}
	helper, result := boxChatEnrollment(ctx, b.directory, entry.caller.app)
	if result.Outcome != messageswire.BoxChatOutcomeAnswered {
		return 0, 0, errors.New("the box's chat helper is unavailable")
	}
	boxed := make([]messageRetainedChat, 0, len(chats))
	live := make(map[string]bool, len(chats))
	for _, chat := range chats {
		boxed = append(boxed, messageRetainedChat{VendorChat: chat.ChatID, Title: chat.Title})
		live[chat.ChatID] = true
	}
	account, scope := entry.caller.account, entry.caller.entry.Subject
	if !b.directory.lock(ctx) {
		return 0, 0, ctx.Err()
	}
	retained, retired, err := b.store.reconcileAdmittedLauncherRoster(ctx, account, helper.Program, scope, helper.enrollmentIdentity, boxed, complete)
	if err == nil && complete && b.directory.nativeInboxes != nil {
		book := b.directory.nativeInboxes
		for key, row := range book.rows {
			if row.launcherBox == scope && row.subject.Account == account && row.application == entry.caller.app.helper &&
				row.chatID != "" && !live[row.chatID] {
				book.retireLocked(key, row)
			}
		}
	}
	if err == nil {
		b.directory.launcherRosterLocked(entry.caller.app.helper, entry.caller.proc, complete)
	}
	b.directory.unlock()
	if err != nil {
		return 0, 0, err
	}
	if complete {
		entry.messaging.retireAbsent(live)
	}
	finish, stop := durableFinish(ctx)
	defer stop()
	if err := b.store.settleLauncherRetirements(finish, account, helper.Program, scope); err != nil {
		return retained, retired, errBoxChatRetirementPending
	}
	return retained, retired, nil
}

var errBoxChatRetirementPending = errors.New("box chat retirement settlement pending")

func (b *boxChatsBroker) record(ctx context.Context, entry *boxChatsBox, job *boxChatHelperJob, image applicationAgentImage, h *boxChatHelper) (func(), error) {
	file, err := identity.FileKey(job.program)
	if err != nil || file != image.Key || !identity.SameSubjectProgram(job.program, image.Program) {
		return nil, errPresenceCallerRefused
	}
	key := job.occurrence
	if _, _, err := b.prove(ctx, entry.caller, entry); err != nil {
		return nil, err
	}
	generation := b.directory.agentAdmissionGeneration()
	if err := b.directory.checkBoxChatHelperEnrollment(ctx, entry.caller.app.helper, image); err != nil {
		return nil, err
	}
	receipt := &boxChatHelperReceipt{box: entry, job: job, helper: h, image: image}
	b.mu.Lock()
	if b.boxes[entry.caller.entry.Subject] != entry || entry.messaging.ctx.Err() != nil || h.retiring.Load() ||
		b.receipts[key] != nil || b.directory.agentAdmissionGeneration() != generation {
		b.mu.Unlock()
		return nil, errPresenceCallerRefused
	}
	b.receipts[key] = receipt
	b.mu.Unlock()
	return func() { b.endReceipt(key, receipt, time.Now()) }, nil
}

func (b *boxChatsBroker) endReceipt(key boxChatOccurrence, receipt *boxChatHelperReceipt, ended time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.receipts[key] == receipt {
		receipt.ended = ended
		b.signalChange()
	}
}

func (b *boxChatsBroker) helperClaim(ctx context.Context, proc identity.Process, account, session, chat string) (string, applicationAgentImage, error) {
	if proc.StartTime.IsZero() {
		return "", applicationAgentImage{}, nil
	}
	key := boxChatOccurrence{proc.PID, proc.StartTime.UnixNano()}
	b.mu.Lock()
	receipt := b.receipts[key]
	ended := receipt != nil && !receipt.ended.IsZero()
	b.mu.Unlock()
	if receipt == nil {
		return "", applicationAgentImage{}, nil
	}
	owner := receipt.box
	if ended || proc.Recycled || owner.caller.account != account || owner.caller.session != session ||
		owner.messaging.ctx.Err() != nil || receipt.helper.retiring.Load() || chat != "" && receipt.helper.id != chat {
		return "", applicationAgentImage{}, errPresenceCallerRefused
	}
	if !receipt.job.contains(proc.PID, proc.StartTime) {
		return "", applicationAgentImage{}, errPresenceCallerRefused
	}
	if _, _, err := b.prove(ctx, owner.caller, owner); err != nil {
		return "", applicationAgentImage{}, errPresenceCallerRefused
	}
	return owner.caller.entry.Subject, receipt.image, nil
}

func (s *boxChatsBox) close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	s.mu.Unlock()
	s.messaging.Close()
	s.image.Close()
	if s.caller.pin != nil {
		s.caller.pin.Close()
	}
}

// A live box keeps the existing cadence for checking its root occurrence and
// exact Keep. A retired helper receipt keeps its original denial window.
const boxChatCheckEvery = time.Second

// watch checks live boxes and retires ended receipts. An empty broker waits
// for a state change. observeWait lets a fixture witness the actual due channel.
func (b *boxChatsBroker) watch(observeWait func(time.Time, <-chan time.Time)) {
	var boxCheck time.Time
	var timer *time.Timer
	for b.ctx.Err() == nil {
		now := time.Now()
		if !boxCheck.IsZero() && !boxCheck.After(now) {
			boxCheck = now.Add(boxChatCheckEvery)
			b.checkBoxes(b.currentBox)
		}
		now = time.Now()
		hasBoxes, due := b.expireReceipts(now)
		if !hasBoxes {
			boxCheck = time.Time{}
		} else if boxCheck.IsZero() {
			boxCheck = now.Add(boxChatCheckEvery)
		}
		if !boxCheck.IsZero() && (due.IsZero() || boxCheck.Before(due)) {
			due = boxCheck
		}
		var timerC <-chan time.Time
		if !due.IsZero() {
			delay := time.Until(due)
			if timer == nil {
				timer = time.NewTimer(delay)
			} else {
				timer.Reset(delay)
			}
			timerC = timer.C
		}
		if observeWait != nil {
			observeWait(due, timerC)
		}
		select {
		case <-b.ctx.Done():
		case <-b.changed:
		case <-timerC:
		}
		if timerC != nil {
			timer.Stop()
		}
	}
	b.checkBoxes(b.currentBox)
}

func (b *boxChatsBroker) expireReceipts(now time.Time) (hasBoxes bool, next time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for key, receipt := range b.receipts {
		if receipt.ended.IsZero() {
			continue
		}
		due := receipt.ended.Add(boxChatCallBound)
		if !due.After(now) {
			delete(b.receipts, key)
		} else if next.IsZero() || due.Before(next) {
			next = due
		}
	}
	return len(b.boxes) != 0, next
}

// boxCheckProve is the proof the periodic check runs; tests replace it.
var boxCheckProve = (*boxChatsBroker).prove

// boxCheckRetain is the retain decision the periodic check runs; tests
// replace it.
var boxCheckRetain = (*boxChatsBroker).retainDecision

// boxCheckKeepLimit is how long a box session outlives proofs that all ran
// out of time: the bound of one call. A box whose session ended this way
// opens a new one on its next call.
const boxCheckKeepLimit = boxChatCallBound

// currentBox reports whether a box session may stay (RIGHTS-R23). The box's
// image and its right to keep chats are decided again, asking nobody; a
// refusal, however late, ends the session. A decision that could not be
// obtained keeps it. A proof of the box that ran out of its budget says
// nothing about the box: the session stays and the next check asks again,
// until no proof of the box, a call's or this check's, has succeeded for
// boxCheckKeepLimit.
func (b *boxChatsBroker) currentBox(entry *boxChatsBox) bool {
	ctx, cancel := context.WithTimeout(b.ctx, decisionBudget)
	defer cancel()
	_, _, err := boxCheckProve(b, ctx, entry.caller, entry)
	if err == nil {
		// The box itself is proved; only its identity counts toward
		// boxCheckKeepLimit, never a rights decision.
		entry.markProved()
		switch boxCheckRetain(b, ctx, entry) {
		case legacy.ApplicationOutcomeApplied:
			return true
		case legacy.ApplicationOutcomeUnavailable:
			log.Printf("box chats: the right of %s to keep its chats could not be decided; the session stays until the next check", entry.caller.entry.Subject)
			return true
		default:
			log.Printf("box chats: %s may no longer keep its chats; its session ends", entry.caller.entry.Subject)
			return false
		}
	}
	if errors.Is(err, context.DeadlineExceeded) && b.ctx.Err() == nil {
		if since := time.Since(time.Unix(0, entry.provedAt.Load())); since < boxCheckKeepLimit {
			log.Printf("box chats: the check of %s did not finish within %v; the session stays until the next check", entry.caller.entry.Subject, decisionBudget)
			return true
		}
		log.Printf("box chats: %s has not been proved for %v; its session ends and opens again on its next call", entry.caller.entry.Subject, boxCheckKeepLimit)
	}
	return false
}

func (b *boxChatsBroker) checkBoxes(current func(*boxChatsBox) bool) {
	b.mu.Lock()
	boxes := make([]*boxChatsBox, 0, len(b.boxes))
	for _, entry := range b.boxes {
		boxes = append(boxes, entry)
	}
	b.mu.Unlock()
	for _, entry := range boxes {
		if b.ctx.Err() == nil && current(entry) {
			continue
		}
		entry.close()
		b.mu.Lock()
		if b.boxes[entry.caller.entry.Subject] == entry {
			delete(b.boxes, entry.caller.entry.Subject)
		}
		b.mu.Unlock()
	}
}

type boxChatsHandler struct {
	broker *boxChatsBroker
	caller boxChatCaller
	ctx    context.Context
}

func (c boxChatsHandler) Open(vendorChat string) (messageswire.BoxChatReply, error) {
	entry, err := c.broker.attach(c.ctx, c.caller)
	if errors.Is(err, errKeptBoxImage) {
		return boxChatReplyOf(messageswire.BoxChatOutcomeForbidden, errKeptBoxImage.Error()), nil
	}
	if errors.Is(err, errPresenceCallerRefused) {
		return boxChatReplyOf(messageswire.BoxChatOutcomeForbidden, "box_session"), nil
	}
	if err != nil {
		return boxChatReplyOf(messageswire.BoxChatOutcomeUnavailable, "box_session"), nil
	}
	if err := c.broker.authorizeRetain(c.ctx, entry); err != nil {
		return boxChatReplyOf(messageswire.BoxChatOutcomeForbidden, "retained_chat"), nil
	}
	return entry.messaging.open(c.ctx, vendorChat), nil
}

func (c boxChatsHandler) RetainChats(chats []messageswire.BoxChat, complete bool) (messageswire.BoxChatsResult, error) {
	entry, err := c.broker.attach(c.ctx, c.caller)
	var retained, retired int64
	if err == nil {
		retained, retired, err = c.broker.retain(c.ctx, entry, chats, complete)
	}
	switch {
	case errors.Is(err, errKeptBoxImage), errors.Is(err, errPresenceCallerRefused):
		return messageswire.BoxChatsResult{Outcome: messageswire.BoxChatsOutcomeForbidden}, nil
	case errors.Is(err, errMessageRosterConflict):
		return messageswire.BoxChatsResult{Outcome: messageswire.BoxChatsOutcomeInvalid}, nil
	case errors.Is(err, errMessageRosterFull):
		return messageswire.BoxChatsResult{Outcome: messageswire.BoxChatsOutcomeExhausted}, nil
	case errors.Is(err, errBoxChatRetirementPending):
		return messageswire.BoxChatsResult{Outcome: messageswire.BoxChatsOutcomeUnknown}, nil
	case err != nil:
		return messageswire.BoxChatsResult{Outcome: messageswire.BoxChatsOutcomeUnavailable}, nil
	}
	return messageswire.BoxChatsResult{Outcome: messageswire.BoxChatsOutcomePage, Retained: retained, Retired: retired}, nil
}

func (c boxChatsHandler) CallTool(call messageswire.BoxChatCall) (messageswire.BoxChatReply, error) {
	entry := c.broker.session(c.caller)
	if entry == nil || !entry.caller.same(c.caller) {
		return boxChatReplyOf(messageswire.BoxChatOutcomeForbidden, "box_session"), nil
	}
	if _, _, err := c.broker.prove(c.ctx, c.caller, entry); err != nil {
		return boxChatReplyOf(messageswire.BoxChatOutcomeForbidden, errKeptBoxImage.Error()), nil
	}
	return entry.messaging.call(c.ctx, call), nil
}

func (c boxChatsHandler) Close(chatID string) (messageswire.BoxChatReply, error) {
	entry := c.broker.session(c.caller)
	if entry == nil {
		return boxChatReplyOf(messageswire.BoxChatOutcomeAnswered, ""), nil
	}
	if !entry.caller.same(c.caller) {
		return boxChatReplyOf(messageswire.BoxChatOutcomeForbidden, "box_session"), nil
	}
	if _, _, err := c.broker.prove(c.ctx, c.caller, entry); err != nil {
		return boxChatReplyOf(messageswire.BoxChatOutcomeForbidden, errKeptBoxImage.Error()), nil
	}
	return entry.messaging.end(chatID), nil
}
