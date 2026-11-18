//go:build windows

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	legacy "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	"github.com/openabstractions/abstraction-provider-kit/go/box"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	projectwire "github.com/openabstractions/abstractions/serve/go/opencode/session"
)

const openCodeBoxMessageFrame = 1 << 20

type openCodeBoxCaller struct {
	entry   box.Entry
	account string
	session string
	proc    identity.Process
	pin     *identity.Binding
}

func (a openCodeBoxCaller) same(b openCodeBoxCaller) bool {
	return a.entry == b.entry && a.account == b.account && a.session == b.session && sameInboxProcess(a.proc, b.proc)
}

type openCodeRuntimeBox struct {
	caller openCodeBoxCaller
	mu     sync.Mutex
	closed bool
	// image holds the exact root file verified under its native root proof.
	image     *heldApplicationManifest
	proof     keptBox
	messaging *openCodeMessaging
	rosterMu  sync.Mutex
}

type openCodeRuntimeMessages struct {
	ctx       context.Context
	root      string
	state     string
	directory *applicationDirectory
	store     *messageStore
	output    *openCodeHelperOutput
	mu        sync.Mutex
	boxes     map[string]*openCodeRuntimeBox
	receipts  map[openCodeProcessOccurrence]*openCodeBoxHelperReceipt
	changed   chan struct{}
}

type openCodeProcessOccurrence struct {
	pid     int
	started int64
}

type openCodeBoxHelperReceipt struct {
	box    *openCodeRuntimeBox
	helper *openCodeChatHelper
	job    *openCodeHelperJob
	image  applicationAgentImage
	// ended is guarded by the broker lock. Keep the exact tombstone past
	// in-flight inbox calls so a stale boxed peer never becomes unboxed.
	ended time.Time
}

func listenRuntimeOpenCodeMessages(parent context.Context, options runtimeFlags, applications *applicationsHost) (func() error, error) {
	if applications == nil || applications.messages == nil {
		return func() error { return nil }, nil
	}
	endpoint, err := runtimeOpenCodeMessagesEndpoint(options)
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
	l, err := listen.ListenFramed(endpoint, listen.Program)
	if err != nil {
		return nil, err
	}
	l = listen.Sessions(l, listen.SessionOptions{MaxSessions: 8})
	ctx, cancel := context.WithCancel(parent)
	machine := client.NewVerified(runtimeOpenCodeParentEndpoint(endpoint), listen.ServerExpectation{
		Principal: self, Program: program,
	})
	broker := &openCodeRuntimeMessages{ctx: ctx, root: root, state: filepath.Dir(applications.directory.dir),
		directory: applications.directory, store: applications.messages, output: newOpenCodeHelperOutput(ctx, machine),
		boxes: make(map[string]*openCodeRuntimeBox), receipts: make(map[openCodeProcessOccurrence]*openCodeBoxHelperReceipt),
		changed: make(chan struct{}, 1)}
	if !options.privateState {
		removeLegacyOpenCodeHelperLog()
	}
	claim := openCodeBoxClaimFunc(broker.helperClaim)
	broker.directory.openCodeBoxClaim.Store(&claim)
	done := make(chan struct{})
	var workers sync.WaitGroup
	slots := listen.NewCallAdmission(openCodeChatHelpers + 8)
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
				bounded, end := context.WithTimeout(ctx, openCodeCallBound)
				defer end()
				call, err := listen.ReceiveFramed(bounded, conn, listen.Program, openCodeBoxMessageFrame)
				if err != nil {
					return
				}
				defer call.Close()
				caller, err := broker.caller(call)
				if err != nil {
					return
				}
				defer caller.pin.Close()
				dispatcher := &projectwire.SessionMessagesDispatcher{HandlerFor: func(ctx context.Context) projectwire.SessionMessages {
					return openCodeRuntimeMessagesCall{broker: broker, caller: caller, ctx: ctx}
				}}
				frame, err := dispatcher.ExchangeFrameContext(call.WaitContext(), call.Frame)
				if err == nil {
					_ = call.Reply(frame)
				}
			}()
		}
	}()
	watcher := make(chan struct{})
	go func() {
		defer close(watcher)
		broker.watch(nil)
	}()
	return func() error {
		cancel()
		err := l.Close()
		<-done
		workers.Wait()
		<-watcher
		broker.directory.openCodeBoxClaim.CompareAndSwap(&claim, nil)
		return err
	}, nil
}

// caller derives the box only from a native peer with an AppContainer SID
// and admitting job (BoxSubjectOf). WithJobRoot independently proves the
// exact current job when a method checks the kept root.
func (b *openCodeRuntimeMessages) caller(call *listen.FramedCall) (openCodeBoxCaller, error) {
	pin, err := call.RetainProcess()
	if err != nil {
		return openCodeBoxCaller{}, err
	}
	caller, err := b.callerPin(pin)
	if err != nil {
		pin.Close()
	}
	return caller, err
}

func (b *openCodeRuntimeMessages) callerPin(pin *identity.Binding) (openCodeBoxCaller, error) {
	p, subject, session, proc, err := nativeInboxPeer(pin, time.Now())
	if err != nil || subject.Account != b.directory.owner || proc.StartTime.IsZero() {
		return openCodeBoxCaller{}, errPresenceCallerRefused
	}
	scope, ok := identity.BoxSubjectOf(p)
	app, workspace, exact := identity.ParseBoxSubject(scope)
	user, proofErr := p.User.AtLeast(identity.ProofKernel)
	if !ok || !exact || app != openCodeBoxApplication || proofErr != nil || user.Container.Kind != "appcontainer" {
		return openCodeBoxCaller{}, errPresenceCallerRefused
	}
	profile, ok := identity.BoxProfile(app, workspace)
	if !ok || user.Container.ID == "" {
		return openCodeBoxCaller{}, errPresenceCallerRefused
	}
	return openCodeBoxCaller{entry: box.Entry{Subject: scope, Profile: profile, SID: user.Container.ID},
		account: subject.Account, session: session, proc: proc, pin: pin}, nil
}

func (b *openCodeRuntimeMessages) prove(ctx context.Context, caller openCodeBoxCaller, current *openCodeRuntimeBox) (*heldApplicationManifest, keptBox, error) {
	var held *heldApplicationManifest
	var proof keptBox
	err := box.WithJobRoot(b.root, caller.entry, caller.proc, func(root box.JobRoot) error {
		// The native call comes from the exact OpenCode root occurrence.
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
			return current.proof.checkJobRoot(ctx, b.state, current.image, root)
		}
		var err error
		held, proof, err = holdKeptBox(ctx, b.state, openCodeBoxApplication, root.Program)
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

func (b *openCodeRuntimeMessages) session(c openCodeBoxCaller) *openCodeRuntimeBox {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.boxes[c.entry.Subject]
}

func (b *openCodeRuntimeMessages) attach(ctx context.Context, c openCodeBoxCaller) (*openCodeRuntimeBox, error) {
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
	entry = &openCodeRuntimeBox{caller: c, image: held, proof: proof}
	entry.messaging = newOpenCodeMessaging(b.ctx, b.directory, b.output,
		func(ctx context.Context, job *openCodeHelperJob, image applicationAgentImage, h *openCodeChatHelper) (func(), error) {
			return b.record(ctx, entry, job, image, h)
		})
	entry.messaging.holdOpen = func(ctx context.Context, helper applicationAgentImage, chat string) (func(), error) {
		return b.holdOpen(ctx, entry, helper, chat)
	}
	entry.messaging.checkOpen = func(ctx context.Context, helper *openCodeChatHelper) error {
		account := entry.caller.account
		if err := b.directory.checkOpenCodeHelperEnrollment(ctx, helper.image); err != nil {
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

func (b *openCodeRuntimeMessages) keepBox(entry *openCodeRuntimeBox) bool {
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

func (b *openCodeRuntimeMessages) signalChange() {
	select {
	case b.changed <- struct{}{}:
	default:
	}
}

func (b *openCodeRuntimeMessages) authorizeRetain(ctx context.Context, entry *openCodeRuntimeBox) error {
	if _, _, err := b.prove(ctx, entry.caller, entry); err != nil {
		return errKeptBoxImage
	}
	subject := rights.Subject{Account: entry.caller.account, Program: entry.caller.entry.Subject}
	checked := context.WithValue(ctx, boxRetainScopeKey{}, subject)
	switch b.directory.authorized(checked, subject, grants.ApplicationMessageRetainAction, "app:"+openCodeBoxApplication) {
	case legacy.ApplicationOutcomeApplied:
		return nil
	case legacy.ApplicationOutcomeUnavailable:
		return errors.New("OpenCode chat retention unavailable")
	default:
		return errPresenceCallerRefused
	}
}

// Open reserves the box's own one retained row and starts its helper with
// this same scope held against any concurrent complete reconciliation.
func (b *openCodeRuntimeMessages) holdOpen(ctx context.Context, entry *openCodeRuntimeBox, helper applicationAgentImage, chat string) (func(), error) {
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

func (b *openCodeRuntimeMessages) retain(ctx context.Context, entry *openCodeRuntimeBox, chats []projectwire.RetainedChat, complete bool) (int64, int64, error) {
	entry.rosterMu.Lock()
	defer entry.rosterMu.Unlock()
	if err := b.authorizeRetain(ctx, entry); err != nil {
		return 0, 0, err
	}
	helper, result := openCodeEnrollment(ctx, b.directory)
	if result.Outcome != projectwire.MessagesOutcomeAnswered {
		return 0, 0, errors.New("OpenCode's fixed helper is unavailable")
	}
	boxed := make([]messageRetainedChat, 0, len(chats))
	live := make(map[string]bool, len(chats))
	for _, chat := range chats {
		boxed = append(boxed, messageRetainedChat{VendorChat: chat.VendorChat, Title: chat.Title})
		live[chat.VendorChat] = true
	}
	account, scope := entry.caller.account, entry.caller.entry.Subject
	if !b.directory.lock(ctx) {
		return 0, 0, ctx.Err()
	}
	retained, retired, err := b.store.reconcileAdmittedLauncherRoster(ctx, account, helper.Program, scope, helper.enrollmentIdentity, boxed, complete)
	if err == nil && complete && b.directory.nativeInboxes != nil {
		book := b.directory.nativeInboxes
		for key, row := range book.rows {
			if row.launcherBox == scope && row.subject.Account == account && row.application == openCodeMessagingApplication &&
				row.chatID != "" && !live[row.chatID] {
				book.retireLocked(key, row)
			}
		}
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
		return retained, retired, errOpenCodeRetirementPending
	}
	return retained, retired, nil
}

var errOpenCodeRetirementPending = errors.New("OpenCode chat retirement settlement pending")

func (b *openCodeRuntimeMessages) record(ctx context.Context, entry *openCodeRuntimeBox, job *openCodeHelperJob, image applicationAgentImage, h *openCodeChatHelper) (func(), error) {
	file, err := identity.FileKey(job.program)
	if err != nil || file != image.Key || !identity.SameSubjectProgram(job.program, image.Program) {
		return nil, errPresenceCallerRefused
	}
	key := job.occurrence
	if _, _, err := b.prove(ctx, entry.caller, entry); err != nil {
		return nil, err
	}
	generation := b.directory.agentAdmissionGeneration()
	if err := b.directory.checkOpenCodeHelperEnrollment(ctx, image); err != nil {
		return nil, err
	}
	receipt := &openCodeBoxHelperReceipt{box: entry, job: job, helper: h, image: image}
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

func (b *openCodeRuntimeMessages) endReceipt(key openCodeProcessOccurrence, receipt *openCodeBoxHelperReceipt, ended time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.receipts[key] == receipt {
		receipt.ended = ended
		b.signalChange()
	}
}

func (b *openCodeRuntimeMessages) helperClaim(ctx context.Context, proc identity.Process, account, session, chat string) (string, applicationAgentImage, error) {
	if proc.StartTime.IsZero() {
		return "", applicationAgentImage{}, nil
	}
	key := openCodeProcessOccurrence{proc.PID, proc.StartTime.UnixNano()}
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

func (s *openCodeRuntimeBox) close() {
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
const openCodeBoxCheckEvery = time.Second

// watch checks live boxes and retires ended receipts. An empty broker waits
// for a state change. observeWait lets a fixture witness the actual due channel.
func (b *openCodeRuntimeMessages) watch(observeWait func(time.Time, <-chan time.Time)) {
	var boxCheck time.Time
	var timer *time.Timer
	for b.ctx.Err() == nil {
		now := time.Now()
		if !boxCheck.IsZero() && !boxCheck.After(now) {
			boxCheck = now.Add(openCodeBoxCheckEvery)
			b.checkBoxes(b.currentBox)
		}
		now = time.Now()
		hasBoxes, due := b.expireReceipts(now)
		if !hasBoxes {
			boxCheck = time.Time{}
		} else if boxCheck.IsZero() {
			boxCheck = now.Add(openCodeBoxCheckEvery)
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

func (b *openCodeRuntimeMessages) expireReceipts(now time.Time) (hasBoxes bool, next time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for key, receipt := range b.receipts {
		if receipt.ended.IsZero() {
			continue
		}
		due := receipt.ended.Add(openCodeCallBound)
		if !due.After(now) {
			delete(b.receipts, key)
		} else if next.IsZero() || due.Before(next) {
			next = due
		}
	}
	return len(b.boxes) != 0, next
}

func (b *openCodeRuntimeMessages) currentBox(entry *openCodeRuntimeBox) bool {
	ctx, cancel := context.WithTimeout(b.ctx, decisionBudget)
	defer cancel()
	_, _, err := b.prove(ctx, entry.caller, entry)
	return err == nil
}

func (b *openCodeRuntimeMessages) checkBoxes(current func(*openCodeRuntimeBox) bool) {
	b.mu.Lock()
	boxes := make([]*openCodeRuntimeBox, 0, len(b.boxes))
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

type openCodeRuntimeMessagesCall struct {
	broker *openCodeRuntimeMessages
	caller openCodeBoxCaller
	ctx    context.Context
}

func (c openCodeRuntimeMessagesCall) Connect(bool) (projectwire.MessagesReply, error) {
	entry := c.broker.session(c.caller)
	if entry != nil && !entry.caller.same(c.caller) {
		return openCodeMessagesReply(projectwire.MessagesOutcomeRefused, "box_session"), nil
	}
	held, _, err := c.broker.prove(c.ctx, c.caller, entry)
	if err != nil {
		return openCodeMessagesReply(projectwire.MessagesOutcomeRefused, errKeptBoxImage.Error()), nil
	}
	if held != nil {
		held.Close()
	}
	_, reply := openCodeEnrollment(c.ctx, c.broker.directory)
	return reply, nil
}

func (c openCodeRuntimeMessagesCall) Open(vendorChat string) (projectwire.MessagesReply, error) {
	entry, err := c.broker.attach(c.ctx, c.caller)
	if errors.Is(err, errKeptBoxImage) {
		return openCodeMessagesReply(projectwire.MessagesOutcomeRefused, errKeptBoxImage.Error()), nil
	}
	if errors.Is(err, errPresenceCallerRefused) {
		return openCodeMessagesReply(projectwire.MessagesOutcomeRefused, "box_session"), nil
	}
	if err != nil {
		return openCodeMessagesReply(projectwire.MessagesOutcomeUnavailable, "box_session"), nil
	}
	if err := c.broker.authorizeRetain(c.ctx, entry); err != nil {
		return openCodeMessagesReply(projectwire.MessagesOutcomeRefused, "retained_chat"), nil
	}
	return entry.messaging.open(c.ctx, vendorChat), nil
}

func (c openCodeRuntimeMessagesCall) RetainChats(chats []projectwire.RetainedChat, complete bool) (projectwire.RetainChatsResult, error) {
	entry, err := c.broker.attach(c.ctx, c.caller)
	var retained, retired int64
	if err == nil {
		retained, retired, err = c.broker.retain(c.ctx, entry, chats, complete)
	}
	switch {
	case errors.Is(err, errKeptBoxImage), errors.Is(err, errPresenceCallerRefused):
		return projectwire.RetainChatsResult{Outcome: projectwire.RetainChatsOutcomeForbidden}, nil
	case errors.Is(err, errMessageRosterConflict):
		return projectwire.RetainChatsResult{Outcome: projectwire.RetainChatsOutcomeInvalid}, nil
	case errors.Is(err, errMessageRosterFull):
		return projectwire.RetainChatsResult{Outcome: projectwire.RetainChatsOutcomeExhausted}, nil
	case errors.Is(err, errOpenCodeRetirementPending):
		return projectwire.RetainChatsResult{Outcome: projectwire.RetainChatsOutcomeUnknown}, nil
	case err != nil:
		return projectwire.RetainChatsResult{Outcome: projectwire.RetainChatsOutcomeUnavailable}, nil
	}
	return projectwire.RetainChatsResult{Outcome: projectwire.RetainChatsOutcomePage, Retained: retained, Retired: retired}, nil
}

func (c openCodeRuntimeMessagesCall) Call(call projectwire.MessagesCall) (projectwire.MessagesReply, error) {
	entry := c.broker.session(c.caller)
	if entry == nil || !entry.caller.same(c.caller) {
		return openCodeMessagesReply(projectwire.MessagesOutcomeRefused, "box_session"), nil
	}
	if _, _, err := c.broker.prove(c.ctx, c.caller, entry); err != nil {
		return openCodeMessagesReply(projectwire.MessagesOutcomeRefused, errKeptBoxImage.Error()), nil
	}
	return entry.messaging.call(c.ctx, call), nil
}

func (c openCodeRuntimeMessagesCall) End(chatID string) (projectwire.MessagesReply, error) {
	entry := c.broker.session(c.caller)
	if entry == nil {
		return openCodeMessagesReply(projectwire.MessagesOutcomeAnswered, ""), nil
	}
	if !entry.caller.same(c.caller) {
		return openCodeMessagesReply(projectwire.MessagesOutcomeRefused, "box_session"), nil
	}
	if _, _, err := c.broker.prove(c.ctx, c.caller, entry); err != nil {
		return openCodeMessagesReply(projectwire.MessagesOutcomeRefused, errKeptBoxImage.Error()), nil
	}
	return entry.messaging.end(chatID), nil
}
