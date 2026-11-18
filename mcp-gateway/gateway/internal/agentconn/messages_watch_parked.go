package agentconn

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"time"

	waitwire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/responderwait"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// maxWatchWaitMs is the longest wait oa_messages_watch takes.
const maxWatchWaitMs = 86_400_000

// parkedRevision is the revision a long watch answers: one value over the
// native page revision and the two Asks wake keys.
func parkedRevision(page string, meta gateway.WatchMetadata) string {
	sum := sha256.Sum256([]byte(page + "\x00" + meta.AsksWake + "\x00" + meta.WaitingAsksWake))
	return "w1." + hex.EncodeToString(sum[:16])
}

// longWatch reports a plain observation whose wait passes the native
// Wait's bound.
func longWatch(in gateway.MessagesWatchInput) bool {
	return in.WaitMs > headersLegacyWaitMs && in.WaitMs <= maxWatchWaitMs && in.Turn == "" && in.Health == "" &&
		in.ReserveWake == "" && in.WakeTicket == "" && in.PromptID == ""
}

// watchParked answers a long plain watch of the chat receiver: at once when
// the caller's revision is stale, otherwise when the page or its Asks keys
// change, when the wait ends, or unavailable when the chat or the call ends.
func (b *messagesBackend) watchParked(call context.Context, receiver *messagesBackend, in gateway.MessagesWatchInput) gateway.MessagesWatchResult {
	if in.AdapterKey != "" && !receiver.adapter.admits(in.AdapterKey, false) {
		slog.WarnContext(call, "oa_messages_watch refused: the adapter key is not the chat's", "chat", receiver.contextName)
		out := watchOutcome(wire.OutcomeInvalid)
		out.Reason = "adapter_key"
		return out
	}
	call, leave := receiver.parkOne(call)
	defer leave()
	if s := agentStdioFrom(call); s != nil {
		var stop context.CancelFunc
		call, stop = context.WithCancel(call)
		defer stop()
		defer s.holdParked(stop)()
	}
	if lifetime := receiver.chatLifetime; lifetime != nil {
		var cancel context.CancelFunc
		call, cancel = context.WithCancel(call)
		defer cancel()
		defer context.AfterFunc(lifetime, cancel)()
	}
	finite := func() gateway.MessagesWatchResult {
		out, err := b.MessagesWatch(call, gateway.MessagesWatchInput{AdapterKey: in.AdapterKey})
		if err == nil && out.Outcome == wire.OutcomePage && parkedRevision(out.Revision, out.WatchMetadata) == in.Revision {
			out, err = b.MessagesWatch(call, gateway.MessagesWatchInput{AdapterKey: in.AdapterKey, Revision: out.Revision, WaitMs: headersLegacyWaitMs})
		}
		if err != nil {
			return watchOutcome(wire.OutcomeUnavailable)
		}
		return out
	}
	out := b.observeParked(call, receiver, parkedWatch{
		same: func(page wire.Page, meta gateway.WatchMetadata) bool {
			return parkedRevision(page.Revision, meta) == in.Revision
		},
		wait:   time.Duration(in.WaitMs) * time.Millisecond,
		finite: finite,
	})
	if out.Outcome == wire.OutcomePage {
		out.Revision = parkedRevision(out.Revision, out.WatchMetadata)
	}
	return out
}

// parkedSlot is one receiver's parked long watch.
type parkedSlot struct{ cancel context.CancelFunc }

// parkOne makes call the receiver's one parked long watch: it ends the
// earlier one, and leave frees the slot when it is still this call's.
func (receiver *messagesBackend) parkOne(call context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancel(call)
	slot := &parkedSlot{cancel: cancel}
	receiver.parkedMu.Lock()
	if earlier := receiver.parked; earlier != nil {
		slog.InfoContext(call, "a new long oa_messages_watch ended the chat's earlier one", "chat", receiver.contextName)
		earlier.cancel()
	}
	receiver.parked = slot
	receiver.parkedMu.Unlock()
	return ctx, func() {
		receiver.parkedMu.Lock()
		if receiver.parked == slot {
			receiver.parked = nil
		}
		receiver.parkedMu.Unlock()
		cancel()
	}
}

// parkedWatch is what one parked observation compares and how long it waits.
// same reports whether the observed state is the caller's; wait 0 waits
// until a change; finite answers when the runtime offers no parked session.
type parkedWatch struct {
	same   func(wire.Page, gateway.WatchMetadata) bool
	wait   time.Duration
	finite func() gateway.MessagesWatchResult
}

type parkedHeadersResult struct {
	page   wire.Page
	parked bool
	err    error
}

func parkedBinding(frame *listen.FrameSession) error {
	pin, err := frame.RetainParkedServerProcess()
	if err != nil {
		return err
	}
	return pin.Close()
}

func (s nativeHeaders) parkedBinding() error {
	return parkedBinding(s.FrameSession)
}

func (o *asksObserver) parkedBinding() error {
	if frame, ok := o.session.(*listen.FrameSession); ok {
		return parkedBinding(frame)
	}
	if checked, ok := o.session.(interface{ parkedBinding() error }); ok {
		return checked.parkedBinding()
	}
	return identity.ErrNoBinding
}

func (b *messagesBackend) observeParked(call context.Context, receiver *messagesBackend, w parkedWatch) gateway.MessagesWatchResult {
	unavailable := watchOutcome(wire.OutcomeUnavailable)
	ctx, release, admitted := receiver.status.admission.Begin(call)
	defer release()
	if !admitted {
		return unavailable
	}
	setup, cancelSetup := context.WithTimeout(ctx, messagesWatchBudget)
	defer cancelSetup()
	current := func() bool {
		b.chatMu.Lock()
		same := b.chatReceiver == receiver
		b.chatMu.Unlock()
		return same && chatReceivingPresence(ctx, b) == nil && chatReceivingPresence(ctx, receiver) == nil
	}
	finite := func() gateway.MessagesWatchResult {
		if !current() {
			return unavailable
		}
		out := w.finite()
		if !current() {
			return unavailable
		}
		return out
	}
	failure := func(err error) gateway.MessagesWatchResult {
		if !current() {
			return unavailable
		}
		outcome, _ := wire.ParseOutcome(messagesWatchFailure(err, "unavailable"))
		return watchOutcome(outcome)
	}
	if b.headerSessions == nil {
		return finite()
	}
	instance := receiver.inboxInstance()
	session, err := b.headerSessions(setup, ctx)
	if err != nil {
		var hello *headersHelloError
		if errors.As(err, &hello) && messagesWatchFailure(err, "unavailable") == "unavailable" && setup.Err() == nil {
			return finite()
		}
		return failure(err)
	}
	defer session.Close()
	checked, ok := session.(interface{ parkedBinding() error })
	if !ok {
		return finite()
	}
	if err := checked.parkedBinding(); err != nil {
		if err == identity.ErrNoBinding {
			return finite()
		}
		return failure(err)
	}
	finish := func(page wire.Page, meta gateway.WatchMetadata) gateway.MessagesWatchResult {
		if !current() || instance == "" || instance != receiver.inboxInstance() {
			return unavailable
		}
		if page.Outcome != wire.OutcomePage || !validMessagesWatchPage(page) {
			if page.Outcome == wire.OutcomePage {
				page.Outcome = wire.OutcomeInvalid
			}
			return watchOutcome(page.Outcome)
		}
		observe, cancel := context.WithTimeout(ctx, messagesWatchBudget)
		defer cancel()
		if (meta.AsksWake != "" || meta.WaitingAsksWake != "") && b.asksEnrollment(observe) != rights.DecisionOutcomePermitted.String() {
			copyAsksWake(&meta, &gateway.WatchMetadata{})
		}
		meta.Context, meta.HealthSupported = receiver.contextName, true
		meta.PeerFullTools, meta.ReplyOnlySender = receiver.peerFullTools(observe, true)
		if page.Wake != "" {
			meta.WakeSender = receiver.wakeSender(observe, page.Headers)
		}
		if observe.Err() != nil || !current() || instance != receiver.inboxInstance() {
			return unavailable
		}
		return gateway.MessagesWatchResult{Page: page, WatchMetadata: meta}
	}
	work, stop := context.WithCancel(ctx)
	defer stop()
	var asks *asksObserver
	var meta gateway.WatchMetadata
	var observeAsks bool
	if b.asksAnswering {
		switch b.asksEnrollment(setup) {
		case rights.DecisionOutcomePermitted.String():
			observeAsks = true
		case rights.DecisionOutcomeDenied.String(), rights.DecisionOutcomeNotGranted.String(), rights.DecisionOutcomeForbidden.String():
			// The independent Messages watch can park without Asks authority.
		default:
			// An unreadable Asks grant keeps the earlier bounded combined path.
			return finite()
		}
	}
	if observeAsks {
		if b.openResponderObserve == nil {
			return finite()
		}
		asks, err = b.openResponderObserve(setup, work)
		if errors.Is(err, errAsksObserveLegacy) {
			return finite()
		}
		if err != nil {
			return failure(err)
		}
		defer asks.Close()
		err := asks.parkedBinding()
		if err == identity.ErrNoBinding {
			return finite()
		}
		if err != nil {
			return failure(err)
		}
		// Seed Observe before reading eligibility. A change between the Mod's
		// page and this seed is picked up by the confirmed wake snapshot.
		b.readAsksWake(setup, &meta)
	}
	page, err := session.wait(setup, receiver.contextName, "", 0)
	if err != nil {
		return failure(err)
	}
	if page.Outcome != wire.OutcomePage || !validMessagesWatchPage(page) || page.Revision == "" || !w.same(page, meta) {
		return finish(page, meta)
	}
	cancelSetup()
	changes := make(chan gateway.WatchMetadata, 1)
	var asksDone <-chan error
	if asks != nil {
		done := make(chan error, 1)
		asksDone = done
		go func() {
			done <- asks.follow(func(observe context.Context, waiting *waitwire.WaitingPage) {
				var next gateway.WatchMetadata
				b.readAsksWakeFrom(observe, &next, waiting)
				if w.same(page, next) || observe.Err() != nil {
					return
				}
				select {
				case changes <- next:
				default:
				}
			})
		}()
		defer func() {
			stop()
			if asksDone != nil {
				<-asksDone
			}
		}()
	}
	result := make(chan parkedHeadersResult, 1)
	go func() {
		next, parked, err := session.waitHeaders(work, receiver.contextName, page, 0)
		result <- parkedHeadersResult{page: next, parked: parked, err: err}
	}()
	defer func() {
		stop()
		if result != nil {
			<-result
		}
	}()
	var expire <-chan time.Time
	if w.wait > 0 {
		timer := time.NewTimer(w.wait)
		defer timer.Stop()
		expire = timer.C
	}
	select {
	case <-expire:
		return finish(page, meta)
	case next := <-result:
		result = nil
		if next.err != nil {
			return failure(next.err)
		}
		if !next.parked {
			return unavailable
		}
		if next.page.Outcome == wire.OutcomeGap {
			observe, cancel := context.WithTimeout(ctx, messagesWatchBudget)
			next.page, err = session.wait(observe, receiver.contextName, "", 0)
			cancel()
			if err != nil {
				return failure(err)
			}
		} else if next.page.Outcome == wire.OutcomePage && next.page.Revision == page.Revision {
			return unavailable
		}
		if asks != nil {
			observe, cancel := context.WithTimeout(ctx, messagesWatchBudget)
			b.readAsksWake(observe, &meta)
			cancel()
		}
		return finish(next.page, meta)
	case meta := <-changes:
		return finish(page, meta)
	case err := <-asksDone:
		asksDone = nil
		return failure(err)
	case <-ctx.Done():
		return unavailable
	}
}

// watchOutcome is a watch answer that carries only its outcome.
func watchOutcome(outcome wire.Outcome) gateway.MessagesWatchResult {
	return gateway.MessagesWatchResult{Page: wire.Page{Outcome: outcome}, WatchMetadata: gateway.WatchMetadata{HealthSupported: true}}
}
