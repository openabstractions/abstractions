package agentconn

import (
	"context"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/diagnostic"
	chatpresence "github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/presence"
	"io"
	"log"
	"time"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/readmit"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-identity/listen"
	watch "github.com/openabstractions/abstraction-watch/go"
)

// chatpresence.AnnounceOutcomeError is a non-applied Announce outcome.

// Presence cadences: a 30-second lease. A runtime Hold keeps it for the life
// of this process with no renewal; without one it is renewed every 10
// seconds. Each presence call runs until the end of the lease it protects.
// They are variables only so the chaos tests can run the same composition on
// a short clock.
var (
	agentPresenceLease      = 30 * time.Second
	agentPresenceRenewal    = 10 * time.Second
	agentPresenceRetryDelay = 10 * time.Second
	agentReadmitFirstDelay  = time.Second
)

func runNativeAgentPresenceWithStatus(ctx context.Context, machine *client.Machine, application, contextName string, ready func(string), status *messagesInboxStatus, beforeWithdraw ...func()) error {
	return runNativeAgentPresenceAttempt(ctx, machine, application, contextName, ready, status, false, beforeWithdraw...)
}

// runNativeAgentPresenceAttempt resolves and verifies the native services as
// at helper start, announces a new instance and opens the context.
func runNativeAgentPresenceAttempt(ctx context.Context, machine *client.Machine, application, contextName string, ready func(string), status *messagesInboxStatus, readmit bool, beforeWithdraw ...func()) error {
	return runNativeAgentPresenceAttemptWithTicks(ctx, machine, application, contextName, ready, status, readmit, nil, beforeWithdraw...)
}

func runNativeAgentPresenceAttemptWithTicks(ctx context.Context, machine *client.Machine, application, contextName string, ready func(string), status *messagesInboxStatus, readmit bool, ticks <-chan time.Time, beforeWithdraw ...func()) error {
	if machine == nil {
		return errors.New("agent presence requires a native client")
	}
	directory, err := machine.ResolveService(ctx, client.ApplicationsV2Contract, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		return chatpresence.At(chatpresence.StepResolve, fmt.Errorf("Applications: %w", err))
	}
	binding, err := machine.ResolveService(ctx, client.MessagesContract, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		return chatpresence.At(chatpresence.StepResolve, fmt.Errorf("Messages: %w", err))
	}
	policy := agentPresencePolicy{Readmit: readmit}
	directoryTransport := directory.Transport()
	// Hold needs a native exit source for the announcing process.
	if watch.ExitsPlatformAPI != "" && directoryTransport.Server != nil && directoryTransport.Dialer == nil {
		hold, err := machine.ResolveService(ctx, client.ApplicationsV3Contract, client.Requirements{Scope: client.ScopeLocal})
		if err != nil {
			// Earlier resolvers can have only the applications@2 endpoint.
			var resolution *client.ResolutionError
			if !errors.As(err, &resolution) {
				return chatpresence.At(chatpresence.StepResolve, fmt.Errorf("Applications Hold: %w", err))
			}
			refusal, _ := resolution.Refusal()
			if refusal != wire.ResolutionStatusIncompatible && refusal != wire.ResolutionStatusUnavailable {
				return chatpresence.At(chatpresence.StepResolve, fmt.Errorf("Applications Hold: %w", err))
			}
		} else {
			if directory.Reference().Endpoint != hold.Reference().Endpoint {
				return chatpresence.At(chatpresence.StepResolve, errors.New("Applications Announce and Hold resolved to different endpoints"))
			}
			policy.Hold = func(ctx context.Context, presence wire.ApplicationPresence) (time.Time, wire.ApplicationChange, error) {
				return client.HoldPresence(ctx, hold, presence)
			}
		}
	}
	transport := agentPresenceTransport(binding.Transport())
	return agentPresenceAttemptWithTicks(ctx, generatedPresenceDirectory{wire.NewApplicationsClient(agentPresenceTransport(directoryTransport))}, func(ctx context.Context) nativeMessages {
		return newNativeMessagesClient(ctx, transport)
	}, application, contextName, ready, status, policy, ticks, beforeWithdraw...)
}

// agentPresenceTransport is the transport of the helper's presence calls. A
// presence call's context ends with the lease it protects. The transport's
// own limit is one lease length, and the earlier of the two governs (IPC-D1).
// On a session the call carries its deadline as timeout_ms to a runtime that
// reads it (IPC-A1, IPC-S6), and the runtime's handler ends there. With an
// older runtime, the helper leaving at the deadline ends it.
func agentPresenceTransport(resolved listen.FrameClient) listen.FrameClient {
	transport := resolved.WithDefaults(agentPresenceLease, 0)
	if transport.Dialer == nil {
		transport.Sessions = true
	}
	return transport
}

// agentPresenceAttempt announces a new instance through directory and opens
// the context through native Messages, then renews both until a loss.
func agentPresenceAttempt(ctx context.Context, directory agentPresenceDirectory, native func(context.Context) nativeMessages, application, contextName string, ready func(string), status *messagesInboxStatus, readmit bool, beforeWithdraw ...func()) error {
	return agentPresenceAttemptWithTicks(ctx, directory, native, application, contextName, ready, status, agentPresencePolicy{Readmit: readmit}, nil, beforeWithdraw...)
}

func agentPresenceAttemptWithTicks(ctx context.Context, directory agentPresenceDirectory, native func(context.Context) nativeMessages, application, contextName string, ready func(string), status *messagesInboxStatus, policy agentPresencePolicy, ticks <-chan time.Time, beforeWithdraw ...func()) error {
	agent := agentFor(application)
	if status != nil && (agent != nil || status.chatReceiver) {
		status.routingMu.Lock()
		status.chatSource = true
		status.routingMu.Unlock()
	} else if status != nil {
		log.Printf("agent presence: %s is no agent this helper hosts; its context opens as a plain inbox, and chats it starts find no source", application)
	}
	step := chatpresence.StepInboxOpen
	if status != nil && status.chatReceiver {
		step = chatpresence.StepChatInboxOpen
	}
	open := func(ctx context.Context, instance, contextName string) error {
		result, err := status.openContext(ctx, native(ctx), instance, contextName, nil)
		if err != nil {
			return chatpresence.At(step, err)
		}
		if result.Outcome != messages.OutcomeOpened {
			return chatpresence.At(step, &chatpresence.InboxOutcomeError{Outcome: result.Outcome, Reason: result.Reason})
		}
		return nil
	}
	policy.Cadence = func() (<-chan time.Time, func()) {
		ticker := time.NewTicker(agentPresenceRenewal)
		return ticker.C, ticker.Stop
	}
	if status != nil {
		policy.Admission, policy.Instance = status.admission, status.setInstance
		if status.chatReceiver && status.chatSourceProof != nil {
			policy.BeforeAnnounce = func(ctx context.Context) error {
				// The one source proof of this renewal. The chat inbox open
				// that follows uses the proven source admission without a
				// second runtime call; the runtime checks the source again.
				_, finish, outcome, err := status.chatSourceProof(ctx)
				defer finish()
				if err != nil {
					return chatpresence.At(chatpresence.StepSourceProof, err)
				}
				if outcome != messages.OutcomeOpened {
					return chatpresence.At(chatpresence.StepSourceProof, &chatpresence.InboxOutcomeError{Outcome: outcome})
				}
				return nil
			}
		}
		policy.InboxChanged = status.titleChanges()
		if agent != nil && agent.Presence() {
			_, policy.RoutingChanged = status.receivingPresence()
			policy.Interfaces = func() []wire.ApplicationInterface { value, _ := status.receivingPresence(); return value }
		} else if status.chatReceiver {
			// A chat's changed title or launch opens its inbox again at
			// once, so the runtime lists the chat as its program records it.
			_, policy.RoutingChanged = status.receivingPresence()
		}
	}
	return maintainAgentPresenceWithPolicy(ctx, directory, open, application, contextName, ready, ticks, policy, beforeWithdraw...)
}

var agentReadmitMaxDelay = readmit.MaxDelay

// agentRuntimeAbsentMaxDelay is the longest retry while a helper with a
// runtime readiness source waits for the runtime. The readiness source wakes
// it at once when a runtime starts; the timer covers a start the source
// missed, a few times an hour when OA stays stopped or is removed.
var agentRuntimeAbsentMaxDelay = 15 * time.Minute

// nextReadmitDelay doubles delay up to the cap for the helper: thirty seconds
// without a readiness source, agentRuntimeAbsentMaxDelay with one.
func nextReadmitDelay(delay time.Duration, readiness bool) time.Duration {
	limit := agentReadmitMaxDelay
	if readiness {
		limit = max(limit, agentRuntimeAbsentMaxDelay)
	}
	return min(delay*2, limit)
}

// agentPresenceRefusedRetry is the slow cadence after a refused enrollment or
// a context another holder keeps or version skew. Announce and InboxOpen
// create no question and no enrollment, so a retry only notices when the other
// holder lets the context go.
var agentPresenceRefusedRetry = 5 * time.Minute

// agentRuntimeRecovery observes verified runtime occurrences. The native
// notification only wakes the verifier. A generation is never authorization.
type agentRuntimeRecovery interface {
	generation() uint64
	waitNext(context.Context, uint64) (uint64, error)
}

func waitAgentRuntimeReplacement(ctx context.Context, recovery agentRuntimeRecovery, previous uint64) bool {
	if previous == 0 {
		// The first proof only establishes a baseline when this helper has
		// yet to see a verified runtime. It cannot prove replacement.
		previous = recovery.generation()
		if previous == 0 {
			var err error
			previous, err = recovery.waitNext(ctx, 0)
			if err != nil || previous == 0 {
				return false
			}
		}
	}
	next, err := recovery.waitNext(ctx, previous)
	return err == nil && next > previous && ctx.Err() == nil
}

// parkWake names what ended a parked wait.
type parkWake int

const (
	parkWakeEnded parkWake = iota
	parkWakeReplaced
	parkWakeRequest
	parkWakeRegistered
	parkWakeTurnOn
)

// agentTurnOnMaxDelay caps the retries of a chat parked because its app is
// not turned on in this account: Turn on sends the chat no event, and the
// chat admits again within this delay of it.
var agentTurnOnMaxDelay = 10 * time.Second

// parkRequestObserved, when set, sees each request a parked wait reads and
// whether it retries. Tests set it to follow the wait without sleeping.
var parkRequestObserved func(retry bool)

// parkTurnOnObserved, when set, sees the delay of each retry of a chat parked
// because its app is not turned on, just before its timer starts.
var parkTurnOnObserved func(time.Duration)

// waitAgentRuntimeParked waits on a parked admission. A verified runtime
// replacement after previous, or a completed registration on registered,
// ends it. A request on wanted ends it when now is not before notBefore;
// an earlier request is read and dropped. A nil registered never fires.
func waitAgentRuntimeParked(ctx context.Context, recovery agentRuntimeRecovery, previous uint64, wanted, registered <-chan struct{}, notBefore time.Time, now func() time.Time, turnOn ...<-chan time.Time) parkWake {
	var retry <-chan time.Time
	if len(turnOn) > 0 {
		retry = turnOn[0]
	}
	waiting, cancel := context.WithCancel(ctx)
	defer cancel()
	result := make(chan bool, 1)
	go func() { result <- waitAgentRuntimeReplacement(waiting, recovery, previous) }()
	stop := func(wake parkWake) parkWake {
		cancel()
		<-result
		return wake
	}
	request := func() bool {
		retry := !now().Before(notBefore)
		if parkRequestObserved != nil {
			parkRequestObserved(retry)
		}
		return retry
	}
	for {
		select {
		case replaced := <-result:
			if replaced {
				return parkWakeReplaced
			}
			// A closed recovery source leaves requests and registration.
			for {
				select {
				case <-wanted:
					if request() {
						return parkWakeRequest
					}
				case <-registered:
					return parkWakeRegistered
				case <-retry:
					return parkWakeTurnOn
				case <-ctx.Done():
					return parkWakeEnded
				}
			}
		case <-wanted:
			if request() {
				return stop(parkWakeRequest)
			}
		case <-registered:
			return stop(parkWakeRegistered)
		case <-retry:
			return stop(parkWakeTurnOn)
		case <-ctx.Done():
			return stop(parkWakeEnded)
		}
	}
}

// waitAgentRuntimeOrRetry returns when a verified runtime generation follows
// previous, the retry timer fires, nudge fires, or ctx ends. A nil nudge
// never fires. The generation only wakes the retry; the retry runs the full
// native admission.
func waitAgentRuntimeOrRetry(ctx context.Context, recovery agentRuntimeRecovery, previous uint64, retry <-chan time.Time, nudge <-chan struct{}) (nudged bool) {
	waiting, cancel := context.WithCancel(ctx)
	defer cancel()
	replaced, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		if next, err := recovery.waitNext(waiting, previous); err == nil && next > previous {
			close(replaced)
		}
	}()
	select {
	case <-ctx.Done():
	case <-retry:
		log.Printf("agent presence: admitting again after the retry timer")
	case <-replaced:
		log.Printf("agent presence: admitting again after the runtime became ready")
	case <-nudge:
		log.Printf("agent presence: admitting again for a waiting request")
		nudged = true
	}
	cancel()
	<-done
	return nudged
}

func agentRuntimeEOF(err error) bool {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || listen.CallerClosed(err)
}

// superviseAgentPresence owns one helper's native presence for the whole life
// of its MCP stdio connection (owner, 2026-11-01: the agent connection is
// stable by construction). It returns only when ctx ends. Every loss, the
// first admission included, suspends tools and is retried: a runtime that is
// down, restarting or asleep, a reset pipe, a lapsed lease, a decode error.
// Retries back off from one second to thirty, and with a runtime readiness
// source to agentRuntimeAbsentMaxDelay, which a runtime start cuts short. A context another holder keeps
// for longer than one lease length, or version skew, is retried every five
// minutes and named in tool refusals; a held context is never taken over
// while it is held. A verified runtime generation can reopen a parked
// connection after an ambiguous refusal or runtime EOF. A terminal verdict
// keeps tools refused until the host closes stdio. Re-admission keeps the
// application label, context and process and runs the same native admission.
func superviseAgentPresence(ctx context.Context, attempt func(context.Context, func(string), bool, func()) error, status *messagesInboxStatus, after func(time.Duration) <-chan time.Time, now func() time.Time) {
	var admission *agentToolAdmission
	var recovery agentRuntimeRecovery
	var source *agentToolAdmission
	if status != nil {
		admission = status.admission
		recovery, source = status.recovery, status.chatSourceAdmission
	}
	if recovery != nil {
		defer endAgentParkedRecovery(admission)
	}
	log.Printf("agent presence: started; admitting this chat")
	admission.Supervise()
	delay := agentReadmitFirstDelay
	admitted := false
	var heldSince time.Time
	// The runtime answers InboxOpen forbidden for an instance it does not
	// know, as after a restart between Announce and InboxOpen. An inbox
	// refusal is therefore final only when a fresh attempt confirms it.
	suspect := false
	replacing, parkRetry := false, false
	// lossTold is set once this outage's lost admission is in the log.
	lossTold := false
	// lossNudged is set once a waiting request has woken this outage's
	// retry; later retries follow the doubling backoff, which also serves
	// the requests that wait.
	lossNudged := false
	// parkDelay spaces the retries that requests make while parked.
	parkDelay, parkNotBefore := agentReadmitFirstDelay, time.Time{}
	// turnOnDelay spaces the retries of a chat parked because its app is
	// not turned on; only that refusal retries on a timer.
	turnOnDelay := agentReadmitFirstDelay
	// registrationReadmit is set once a confirmed inbox refusal waited for
	// this process's held registration; it re-admits at most once.
	registrationReadmit := false
	var nudge <-chan struct{}
	// registering is the last registration seen under way before an
	// attempt; one that completes before the refusal is confirmed still
	// re-admits.
	var registering *heldRegistration
	for ctx.Err() == nil {
		if held := ownRegistrationSnapshot(); held != nil {
			registering = held
		}
		var generation uint64
		if recovery != nil {
			if _, err := source.WaitAfterPark(ctx); err != nil {
				return
			}
			generation = recovery.generation()
		}
		err := recoverAgentAttempt(func() error {
			return attempt(ctx, func(instance string) {
				status.setInstance(instance)
				heldSince, delay, suspect = time.Time{}, agentReadmitFirstDelay, false
				parkDelay, parkNotBefore = agentReadmitFirstDelay, time.Time{}
				turnOnDelay = agentReadmitFirstDelay
				if (replacing || parkRetry) && admission.Current() {
					endAgentParkedRecovery(admission)
					replacing, parkRetry = false, false
				}
				if admitted {
					diagnostic.Readmitted(ctx)
				}
				admitted, lossTold, lossNudged = true, false, false
				log.Printf("agent presence: admitted instance=%s", instance)
			}, true, nil)
		})
		if ctx.Err() != nil {
			return
		}
		var lost *chatpresence.LostError
		if errors.As(err, &lost) {
			err = lost.Cause
		}
		if err == nil {
			err = errors.New("agent presence ended without a cause")
		}
		if errors.Is(err, errAgentChatLegacyReplaced) {
			// The host's receiver owner starts a new association. Only this
			// retired route ends, so keep the connection's diagnostic live.
			settleConnectionPresence(status, err)
			return
		}
		if recovery != nil && errors.Is(err, errChatSourceAdmissionUnavailable) {
			waited, waitErr := source.WaitAfterPark(ctx)
			if waitErr != nil {
				return
			}
			if waited {
				// The already-verified generation must not be consumed by
				// an attempt that did not have its admitted source yet.
				continue
			}
		}
		admission.SetReady(false)
		admission.NoteLoss(err, now())
		diagnostic.Loss(ctx, err, status != nil && status.chatReceiver)
		wait := delay
		var inbox *chatpresence.InboxOutcomeError
		held := errors.As(err, &inbox) && inbox.Outcome == messages.OutcomeHeld
		if held && heldSince.IsZero() {
			heldSince = now()
		} else if !held {
			heldSince = time.Time{}
		}
		var announce *chatpresence.AnnounceOutcomeError
		var terminal *chatpresence.TerminalError
		inboxRefusal := errors.As(err, &inbox) && inbox.Outcome == messages.OutcomeForbidden && !errors.As(err, &terminal)
		// An Announce forbidden is confirmed the same way (ruling
		// 2026-11-28, 2): one forbidden can come from runtime state a fresh
		// attempt replaces (F53).
		announceRefusal := errors.As(err, &announce) && announce.Outcome == wire.ApplicationOutcomeForbidden && !errors.As(err, &terminal)
		ambiguous := inboxRefusal || announceRefusal
		final := chatpresence.Final(ctx, err)
		if ambiguous && suspect && !registrationReadmit && registering != nil {
			// The runtime refuses the presence of a program its name question
			// still holds unregistered. The held registration completing is
			// the event that re-admits, once.
			registrationReadmit = true
			if registering.await(ctx) {
				log.Printf("agent presence: admitting again after this program registered")
				heldSince, delay, suspect = time.Time{}, agentReadmitFirstDelay, false
				continue
			}
			if ctx.Err() != nil {
				return
			}
		}
		switch {
		case recovery != nil && (!final || ambiguous) && (replacing || ambiguous && suspect || agentRuntimeEOF(err)):
			if !admission.RecordRefusal(err, false, true) {
				return
			}
			observeAgentParkedRefusal(admission)
			settleConnectionPresence(status, err)
			diagnostic.ObserveReceiving(ctx, "binding_unavailable", "", "")
			step := chatpresence.Step(err)
			if step == "" {
				step = "admission"
			}
			if !replacing && !ambiguous {
				if !lossTold {
					lossTold = true
					log.Printf("agent presence: lost its admission at %s: %s; admitting again until it holds", step, chatpresence.Verdict(err))
				}
				// A runtime that restarts in place keeps its generation
				// source quiet. The ordinary backoff retries the full native
				// admission; a verified generation still wakes it at once.
				// The first waiting request retries at once and shortens the
				// wait; after that the retries double as when no request
				// waits.
				var nudge <-chan struct{}
				retryIn := delay
				if !lossNudged {
					nudge, retryIn = admission.Wanted(), admission.RetryDelay(delay)
				}
				if waitAgentRuntimeOrRetry(ctx, recovery, generation, after(retryIn), nudge) {
					lossNudged = true
				}
				delay = nextReadmitDelay(delay, true)
				continue
			}
			if ambiguous {
				// The refusal may come from runtime state that does not
				// change again, such as a decision the runtime could not
				// make. A verified replacement or the caller's next request
				// retries the full admission; a repeated refusal parks again.
				notTurnedOn := chatpresence.RefusalReason(err) == appNotTurnedOnReason
				if !notTurnedOn || !parkRetry {
					log.Printf("agent presence: parked after a confirmed refusal at %s: %s reason=%q; the next request or a runtime change admits again", chatpresence.Step(err), chatpresence.Verdict(err), chatpresence.RefusalReason(err))
				}
				var turnOn <-chan time.Time
				if notTurnedOn {
					// The app is not turned on in this account. Turn on
					// sends no event, so the chat retries on a timer that
					// stops when the reason changes; requests retry at once.
					if parkTurnOnObserved != nil {
						parkTurnOnObserved(turnOnDelay)
					}
					turnOn = after(turnOnDelay)
					turnOnDelay = min(turnOnDelay*2, agentTurnOnMaxDelay)
					parkNotBefore = time.Time{}
				} else if parkRetry {
					// A request's retry was refused again: later requests
					// retry no sooner than parkDelay after this refusal.
					parkNotBefore = now().Add(parkDelay)
					parkDelay = min(parkDelay*2, agentReadmitMaxDelay)
				}
				var registered <-chan struct{}
				if held := ownRegistrationSnapshot(); held != nil {
					registered = held.done
				}
				switch waitAgentRuntimeParked(ctx, recovery, generation, admission.Wanted(), registered, parkNotBefore, now, turnOn) {
				case parkWakeReplaced:
					// The same change can let a successor in: calls waiting
					// for the hand-over try again.
					noteAgentRelayChange()
					log.Printf("agent presence: admitting again after the runtime became ready")
					replacing, suspect = true, false
					parkDelay, parkNotBefore = agentReadmitFirstDelay, time.Time{}
				case parkWakeRegistered:
					noteAgentRelayChange()
					log.Printf("agent presence: admitting again after a registration changed")
					parkRetry = true
					parkDelay, parkNotBefore = agentReadmitFirstDelay, time.Time{}
				case parkWakeRequest:
					log.Printf("agent presence: admitting again for a waiting request")
					parkRetry = true
				case parkWakeTurnOn:
					parkRetry = true
				}
				if ctx.Err() != nil {
					return
				}
				continue
			}
			log.Printf("agent presence: parked after a lost admission at %s: %s; the next start of OpenAbstractions admits again", step, chatpresence.Verdict(err))
			if !waitAgentRuntimeReplacement(ctx, recovery, generation) {
				// A closed recovery source does not close host stdio or make
				// a timer a substitute for verified generation evidence.
				<-ctx.Done()
				return
			}
			log.Printf("agent presence: admitting again after the runtime became ready")
			replacing, suspect, lossTold, lossNudged = true, false, false, false
			continue
		case final && ambiguous && !suspect:
			// Confirm with one fresh resolve, Announce and InboxOpen one
			// second later.
			suspect = true
			wait = agentReadmitFirstDelay
		case final:
			// The helper parks (ruling 2026-11-26, 1): tools answer refused
			// with the verdict and the next step, the record says so, and
			// the process serves until the host closes stdio.
			admission.Refuse(err, true)
			parkAgentConnection(ctx, err)
			<-ctx.Done()
			return
		case chatpresence.VersionSkew(err) || chatpresence.Invalid(err) || held && now().Sub(heldSince) > agentPresenceLease:
			admission.Refuse(err, false)
			settleConnectionPresence(status, err)
			wait = agentPresenceRefusedRetry
			// Any loss other than a refusal clears the suspicion (ruling
			// 2026-11-28, 2).
			suspect = false
		default:
			suspect = false
			// A predecessor waiting on this first attempt hears the loss and
			// tries again at its next change.
			settleConnectionPresence(status, err)
			delay = nextReadmitDelay(delay, recovery != nil)
			// A tool call waiting for re-admission keeps retries short and
			// starts the next one at once.
			wait = admission.RetryDelay(wait)
			nudge = admission.Wanted()
			if recovery != nil {
				// A runtime that starts while this helper waits wakes it
				// through the readiness source.
				waitAgentRuntimeOrRetry(ctx, recovery, generation, after(wait), nudge)
				nudge = nil
				continue
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-after(wait):
		case <-nudge:
		}
		nudge = nil
	}
}

// settleConnectionPresence gives a plug's first presence its outcome when
// status is the connection's own presence. A chat receiver's outcome
// belongs to that chat.
func settleConnectionPresence(status *messagesInboxStatus, err error) {
	if status != nil && status.chatReceiver {
		return
	}
	if current := currentProcessAgentStdio(); current != nil {
		current.firstPresence.settle(err)
	}
}

// recoverAgentAttempt turns a panic inside one presence attempt into an
// ordinary loss, so the supervisor retries it.
func recoverAgentAttempt(attempt func() error) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			diagnostic.Panic("presence", recovered)
			err = fmt.Errorf("agent presence panic: %v", recovered)
		}
	}()
	return attempt()
}

func maintainAgentPresence(ctx context.Context, directory agentPresenceDirectory, open agentInboxOpen, application, contextName string, ready func(string), ticks <-chan time.Time, beforeWithdraw ...func()) (result error) {
	return maintainAgentPresenceWithPolicy(ctx, directory, open, application, contextName, ready, ticks, agentPresencePolicy{}, beforeWithdraw...)
}

// generatedPresenceDirectory binds each call's context on the generated
// Applications client.
type generatedPresenceDirectory struct{ c *wire.ApplicationsClient }

func (d generatedPresenceDirectory) Announce(ctx context.Context, presence wire.ApplicationPresence) (wire.ApplicationChange, error) {
	return d.c.WithContext(ctx).Announce(presence)
}

func (d generatedPresenceDirectory) Withdraw(ctx context.Context, application, instance string) (wire.ApplicationChange, error) {
	return d.c.WithContext(ctx).Withdraw(application, instance)
}

// agentPresenceDirectory, agentInboxOpen and agentPresencePolicy are the
// presence loop's inputs (gateway/presence).
type (
	agentPresenceDirectory = chatpresence.Directory
	agentInboxOpen         = chatpresence.InboxOpen
	agentPresencePolicy    = chatpresence.Policy
)

// maintainAgentPresenceWithPolicy runs the presence loop on this helper's
// timing and diagnostic record.
func maintainAgentPresenceWithPolicy(ctx context.Context, directory agentPresenceDirectory, open agentInboxOpen, application, contextName string, ready func(string), ticks <-chan time.Time, policy agentPresencePolicy, beforeWithdraw ...func()) error {
	if policy.Lease == nil {
		policy.Lease = func() time.Duration { return agentPresenceLease }
	}
	if policy.RetryDelay == nil {
		policy.RetryDelay = func() time.Duration { return agentPresenceRetryDelay }
	}
	if policy.Observe == nil {
		policy.Observe = func(ctx context.Context, event string, err error) { diagnostic.Observe(ctx, event, err) }
	}
	if policy.Established == nil {
		policy.Established = diagnostic.Established
	}
	return chatpresence.Maintain(ctx, directory, open, application, contextName, ready, ticks, policy, beforeWithdraw...)
}
