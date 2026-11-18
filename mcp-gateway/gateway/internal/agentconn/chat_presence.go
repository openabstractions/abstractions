package agentconn

import (
	"context"
	"errors"
	chatpresence "github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/presence"
	"log"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

var errChatSourceAdmissionUnavailable = errors.New("actual native source admission unavailable")
var errAgentChatLegacyReplaced = errors.New("legacy native chat has a fresh inbox")

func (b *messagesBackend) chatSourceUnavailableError() error {
	if b.status == nil || b.status.admission == nil {
		return errChatSourceAdmissionUnavailable
	}
	a := b.status.admission
	// A source refused for version skew or a held context carries that
	// refusal, so the chat receiver retries it as slowly and names it.
	state := a.Snapshot()
	refused, lost := state.Refused, state.Lost
	return errors.Join(errChatSourceAdmissionUnavailable, refused, lost)
}

// The canonical claim uses the original source's retained admission and its
// transport context. It creates no new source or authority on re-admission.
// chatSourceProof proves the source admission with one runtime call, waiting
// briefly for a source that is re-admitting; chatSourceClient uses the source
// admission as it stands. A source that is not admitted is a loss, unless its
// own admission received a final verdict.
func (b *messagesBackend) chatSourceProof(ctx context.Context) (nativeMessages, func(), wire.Outcome, error) {
	return b.chatSource(ctx, true)
}

func (b *messagesBackend) chatSourceClient(ctx context.Context) (nativeMessages, func(), wire.Outcome, error) {
	return b.chatSource(ctx, false)
}

func (b *messagesBackend) chatSource(ctx context.Context, prove bool) (nativeMessages, func(), wire.Outcome, error) {
	if ctx.Err() != nil {
		return nil, func() {}, wire.OutcomeUnavailable, ctx.Err()
	}
	var call context.Context
	var finish func()
	var admitted bool
	if prove {
		call, finish, admitted = b.BeginNativeTool(ctx, "oa_messages_watch")
	} else if b.status != nil {
		call, finish, admitted = b.status.admission.Begin(ctx)
	} else {
		call, finish, admitted = ctx, func() {}, true
	}
	if !admitted {
		finish()
		// The source's own verdict is final here too; its supervisor has
		// already ended the helper. A source whose connection is closing is
		// a loss: the receiver's context ends with it.
		if b.status != nil && b.status.admission != nil {
			a := b.status.admission
			state := a.Snapshot()
			final, closed := state.Final, state.Closed
			if final && !closed {
				return nil, func() {}, wire.OutcomeUnavailable, a.FinalError()
			}
		}
		return nil, func() {}, wire.OutcomeUnavailable, b.chatSourceUnavailableError()
	}
	cancel := func() {}
	if b.status != nil && b.status.admission != nil {
		call, cancel = context.WithDeadline(call, b.status.admission.Budget())
	}
	done := func() { cancel(); finish() }
	client, err := b.native(call)
	if err != nil {
		done()
		if chatpresence.VersionSkew(err) {
			// Skew is retried slowly and named; it is no availability loss.
			return nil, func() {}, wire.OutcomeUnavailable, err
		}
		return nil, func() {}, wire.OutcomeUnavailable, errors.Join(errChatSourceAdmissionUnavailable, err)
	}
	return client, done, wire.OutcomeOpened, nil
}

// errChatOther refuses binding a connection to a chat other than the one it
// serves.
var errChatOther = errors.New("canonical chat changed")

func (b *messagesBackend) bindChatID(thread string) error {
	b.chatMu.Lock()
	defer b.chatMu.Unlock()
	if b.chatID != "" && b.chatID != thread {
		return errChatOther
	}
	b.chatID = thread
	return nil
}

// boundChatID is the chat this connection serves, or "".
func (b *messagesBackend) boundChatID() string {
	b.chatMu.Lock()
	defer b.chatMu.Unlock()
	return b.chatID
}

func (b *messagesBackend) newChatReceiver(ctx context.Context, configure ...func(*messagesBackend) error) (*messagesBackend, func(), error) {
	if ctx.Err() != nil {
		return nil, nil, ctx.Err()
	}
	b.chatMu.Lock()
	priorContext, replacement, chatID, launch, predecessor := b.chatContext, b.chatReplacement, b.chatID, b.chatLaunch, b.chatPredecessor
	b.chatMu.Unlock()
	if chatID == "" || b.chatPresence == nil {
		return nil, nil, errors.New("canonical chat receiving unavailable")
	}
	log.Printf("agent chat: proving this program's inbox before the chat opens")
	native, finishSource, sourceOutcome, err := b.chatSourceProof(ctx)
	defer finishSource()
	log.Printf("agent chat: inbox proof outcome=%s err=%v", sourceOutcome, err)
	if err != nil {
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		return nil, nil, err
	}
	if sourceOutcome != wire.OutcomeOpened {
		b.status.recordChatOpenOutcome(sourceOutcome)
		return nil, nil, &chatpresence.InboxOutcomeError{Outcome: sourceOutcome}
	}
	// This lease occurrence is captured once per dispatch. Re-admission keeps
	// b's original native process/source context and independently bound chat.
	sourceInstance := b.inboxInstance()
	var generation uint64
	if b.status != nil && b.status.recovery != nil {
		generation = b.status.recovery.generation()
	}
	log.Printf("agent chat: opening the chat inbox at the runtime")
	allocated, err := openChatInbox(native, sourceInstance, b.contextName, "", wire.ChatBinding{ChatID: chatID, SourceInstance: sourceInstance, Launch: launch}, predecessor)
	log.Printf("agent chat: chat inbox outcome=%s err=%v", allocated.Outcome, err)
	if err != nil {
		// Transport, decode and service errors are losses, never verdicts.
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		if chatpresence.VersionSkew(err) {
			return nil, nil, err
		}
		return nil, nil, errors.Join(errChatSourceAdmissionUnavailable, err)
	}
	b.status.recordChatOpenOutcome(allocated.Outcome)
	switch allocated.Outcome {
	case wire.OutcomePage, wire.OutcomeOpened:
	case wire.OutcomeForbidden, wire.OutcomeEnded:
		// The runtime's enrollment verdict on this chat.
		return nil, nil, &chatpresence.TerminalError{Cause: &chatpresence.InboxOutcomeError{Outcome: allocated.Outcome}}
	default:
		return nil, nil, errors.Join(errChatSourceAdmissionUnavailable, &chatpresence.InboxOutcomeError{Outcome: allocated.Outcome})
	}
	if !chatpresence.RoutingContext.MatchString(allocated.Context) {
		return nil, nil, errors.Join(errChatSourceAdmissionUnavailable, errors.New("native chat allocation unavailable"))
	}
	contextName := allocated.Context
	expected := priorContext
	if replacement != "" {
		expected = replacement
	}
	if expected != "" && expected != contextName {
		return nil, nil, &chatpresence.TerminalError{Cause: chatpresence.ErrContextChanged}
	}
	status := &messagesInboxStatus{admission: newChatReceiverAdmission(), chatReceiver: true, routingBound: true, chatSource: true, chatID: chatID, chatSourceInstance: b.inboxInstance, chatSourceContext: b.contextName}
	status.chatLaunch = launch
	status.chatPredecessor = predecessor
	status.chatSourceProof = b.chatSourceProof
	status.chatSourceClient = b.chatSourceClient
	if b.status != nil {
		status.recovery = b.status.recovery
		status.chatSourceAdmission = b.status.admission
	}
	if status.recovery != nil && replacement == "" {
		status.admittedRuntime = generation
		status.chatReplaced = make(chan struct{})
		status.authorizeChatReplace = func(old, fresh string) bool {
			b.chatMu.Lock()
			defer b.chatMu.Unlock()
			if b.chatContext != old || b.chatID != chatID || b.chatReplacement != "" ||
				b.chatReceiver == nil || b.chatReceiver.status != status {
				return false
			}
			b.chatReplacement = fresh
			return true
		}
	}
	b.chatMu.Lock()
	adapter := b.adapter
	b.chatMu.Unlock()
	receiver := &messagesBackend{Backend: b.Backend, application: b.app(), contextName: contextName, native: b.native, headerSessions: b.headerSessions, status: status, chatID: chatID, adapter: adapter, replyOnly: b.replyOnly, decideFullTools: b.decideFullTools, heldActions: b.heldActions, unanswered: b.unansweredPages(), agentNames: b.agentNames}
	for _, prepare := range configure {
		if err := prepare(receiver); err != nil {
			return nil, nil, err
		}
	}
	receiving, cancel := context.WithCancel(ctx)
	receiver.chatLifetime = receiving
	done := make(chan struct{})
	// Its presence owner starts below. A tool call that finds the receiver
	// first waits for that owner's admission instead of answering at once.
	status.admission.Supervise()
	b.chatMu.Lock()
	if b.chatContext != priorContext || b.chatReplacement != replacement || b.chatID != chatID {
		b.chatMu.Unlock()
		cancel()
		return nil, nil, &chatpresence.TerminalError{Cause: chatpresence.ErrContextChanged}
	}
	b.chatContext = contextName
	b.chatReceiver = receiver
	if b.chatBound != nil {
		close(b.chatBound)
		b.chatBound = nil
	}
	b.chatMu.Unlock()
	go func() {
		defer close(done)
		superviseAgentPresence(receiving, func(ctx context.Context, ready func(string), readmit bool, _ func()) error {
			return b.chatPresence(ctx, contextName, status, ready, readmit)
		}, status, time.After, time.Now)
	}()
	return receiver, func() {
		cancel()
		<-done
		b.chatMu.Lock()
		if b.chatReceiver == receiver {
			b.chatReceiver = nil
		}
		b.chatMu.Unlock()
	}, nil
}

// followChatReceiver owns the receiver for one host chat.
// Each fresh inbox starts its own watches and wake receipts.
func (b *messagesBackend) followChatReceiver(ctx context.Context, configure func(context.Context, *messagesBackend) error) (func(), error) {
	return b.followChatReceiverFor(ctx, nil, configure)
}

// followChatReceiverFor is followChatReceiver whose first open also ends
// with call, the tool call that asked for it. The receiver it opens lives
// for ctx.
func (b *messagesBackend) followChatReceiverFor(ctx, call context.Context, configure func(context.Context, *messagesBackend) error) (func(), error) {
	lifetime, stop := context.WithCancel(ctx)
	open := func(call context.Context) (*messagesBackend, func(), error) {
		route, cancel := context.WithCancel(lifetime)
		unwatch := func() bool { return true }
		if call != nil {
			unwatch = context.AfterFunc(call, cancel)
		}
		receiver, release, err := b.newChatReceiver(route, func(receiver *messagesBackend) error {
			return configure(route, receiver)
		})
		if !unwatch() && err == nil {
			release()
			err = context.Cause(call)
		}
		if err != nil {
			cancel()
			return nil, nil, err
		}
		return receiver, func() { cancel(); release() }, nil
	}
	log.Printf("agent chat: opening the chat's receiver")
	receiver, release, err := open(call)
	if err != nil {
		log.Printf("agent chat: the chat's receiver did not open: %v", err)
		stop()
		return nil, err
	}
	log.Printf("agent chat: the chat's receiver opened")
	done := make(chan struct{})
	go func() {
		defer close(done)
		select {
		case <-lifetime.Done():
			release()
			return
		case <-receiver.status.chatReplaced:
			release()
		}
		delay := agentReadmitFirstDelay
		for lifetime.Err() == nil {
			if _, waitErr := b.status.admission.WaitAfterPark(lifetime); waitErr != nil {
				return
			}
			_, release, err := open(nil)
			if err == nil {
				defer release()
				<-lifetime.Done()
				return
			}
			if chatpresence.Final(lifetime, err) || !errors.Is(err, errChatSourceAdmissionUnavailable) {
				return
			}
			timer := time.NewTimer(delay)
			select {
			case <-lifetime.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			delay = min(delay*2, agentReadmitMaxDelay)
		}
	}()
	return func() { stop(); <-done }, nil
}

func (b *messagesBackend) chatBodyBackend(ctx context.Context) (*messagesBackend, bool) {
	return b.chatBody(ctx, false)
}

// chatBoundBackend is chatBodyBackend for a model's own tool call. A call
// that arrives before the host has bound this connection's chat, as an
// inbox open at the start of a chat can, waits for that binding under the
// call's admission deadline. The host's watch keeps chatBodyBackend: an
// unbound watch answers unavailable at once, and the host binds again.
func (b *messagesBackend) chatBoundBackend(ctx context.Context) (*messagesBackend, bool) {
	return b.chatBody(ctx, true)
}

func (b *messagesBackend) chatBody(ctx context.Context, awaitBinding bool) (*messagesBackend, bool) {
	// A tool call carries its admission deadline: a chat receiver that is
	// re-admitting its context, as after a runtime stall, gets the same
	// bounded wait as the connection's own admission.
	until, waits := ctx.Value(agentAdmissionUntilKey{}).(time.Time)
	var receiver *messagesBackend
	for {
		b.chatMu.Lock()
		required := b.requireChat
		receiver = b.chatReceiver
		var bound chan struct{}
		if required && receiver == nil && awaitBinding && waits {
			if b.chatBound == nil {
				b.chatBound = make(chan struct{})
			}
			bound = b.chatBound
		}
		b.chatMu.Unlock()
		if !required {
			return b, true
		}
		if receiver != nil {
			break
		}
		if bound == nil {
			return nil, false
		}
		expired, stop := chatpresence.TimerAt(until)
		select {
		case <-bound:
			stop()
		case <-expired:
			return nil, false
		case <-ctx.Done():
			stop()
			return nil, false
		}
	}
	if !waits && chatReceivingPresence(ctx, receiver) != nil || !awaitChatReceiving(ctx, receiver, until) {
		return nil, false
	}
	return receiver, true
}

// awaitChatReceiving waits until receiver's chat admission is ready, as
// while a receiver that has just opened admits its context, for as long as
// until allows. It reports whether the receiver receives.
func awaitChatReceiving(ctx context.Context, receiver *messagesBackend, until time.Time) bool {
	for chatReceivingPresence(ctx, receiver) != nil {
		if ctx.Err() != nil || receiver.status == nil || !receiver.status.admission.Await(ctx, until) {
			return false
		}
	}
	return true
}

func (s *messagesInboxStatus) setChatTitle(title string) {
	s.routingMu.Lock()
	title = hostChatTitle(title)
	changed := s.chatTitle != title
	s.chatTitle = title
	if changed && s.titleChanged != nil {
		select {
		case s.titleChanged <- struct{}{}:
		default:
		}
	}
	s.routingMu.Unlock()
}

// titleChanges is the signal setChatTitle gives when the chat's title
// changes. The presence opens the inbox again with the new title over its
// held instance.
func (s *messagesInboxStatus) titleChanges() <-chan struct{} {
	if s == nil {
		return nil
	}
	s.routingMu.Lock()
	defer s.routingMu.Unlock()
	if s.titleChanged == nil {
		s.titleChanged = make(chan struct{}, 1)
	}
	return s.titleChanged
}
