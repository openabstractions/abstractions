package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-identity/listen"
	watch "github.com/openabstractions/abstraction-watch/go"
	"github.com/openabstractions/abstractions/mcp-gateway/nativecli"
)

// agentPresenceDirectory is implemented by the existing authenticated
// Applications client. Names are routing metadata; the service checks the
// caller's native account, program, session and kept agent enrollment.
type agentPresenceDirectory interface {
	Announce(context.Context, wire.ApplicationPresence) (wire.ApplicationChange, error)
	Withdraw(context.Context, string, string) (wire.ApplicationChange, error)
}

// agentInboxOpen forwards the retained instance/context to Messages.InboxOpen.
// Its adapter accepts only the generated opened outcome. It grants no rights.
type agentInboxOpen func(context.Context, string, string) error

type agentInboxOutcomeError struct{ outcome messages.Outcome }

func (e *agentInboxOutcomeError) Error() string { return "agent inbox: " + e.outcome.String() }

// agentPresenceTerminalError is a final verdict on this connection that no
// enrollment outcome carries: the runtime moved the chat to another context,
// or the connection's admission already ended.
type agentPresenceTerminalError struct{ cause error }

func (e *agentPresenceTerminalError) Error() string { return e.cause.Error() }
func (e *agentPresenceTerminalError) Unwrap() error { return e.cause }

// Presence steps. A loss names the step that failed (helper-lifecycle
// last_loss_step), and a final verdict names the step that received it.
const (
	agentStepResolve       = "resolve"
	agentStepSourceProof   = "source_proof"
	agentStepAnnounce      = "announce"
	agentStepInboxOpen     = "inbox_open"
	agentStepChatInboxOpen = "chat_inbox_open"
	agentStepLeaseExpired  = "lapsed"
)

func validAgentPresenceStep(step string) bool {
	switch step {
	case agentStepResolve, agentStepSourceProof, agentStepAnnounce, agentStepInboxOpen, agentStepChatInboxOpen, agentStepLeaseExpired:
		return true
	}
	return false
}

// agentPresenceStepError names the presence step an error came from.
type agentPresenceStepError struct {
	step  string
	cause error
}

func (e *agentPresenceStepError) Error() string {
	return "agent presence " + strings.ReplaceAll(e.step, "_", " ") + ": " + e.cause.Error()
}
func (e *agentPresenceStepError) Unwrap() error { return e.cause }

func agentPresenceAt(step string, err error) error {
	if err == nil {
		return nil
	}
	var named *agentPresenceStepError
	if errors.As(err, &named) {
		return err
	}
	return &agentPresenceStepError{step: step, cause: err}
}

// agentPresenceOpenError names an inbox open failure that names no step of
// its own. A cancellation stays the bare leaf agentPresenceCompletion drops
// when the connection ends.
func agentPresenceOpenError(err error) error {
	if errors.Is(err, context.Canceled) {
		return err
	}
	return agentPresenceAt(agentStepInboxOpen, err)
}

// agentPresenceStep is the step a presence error names, or "".
func agentPresenceStep(err error) string {
	var step *agentPresenceStepError
	if errors.As(err, &step) {
		return step.step
	}
	return ""
}

// transientAgentPresence reports a tool call's proof that ended without an
// answer. It suspends that admission and proves no loss.
func transientAgentPresence(err error) bool {
	var inbox *agentInboxOutcomeError
	// Same-status upkeep uncertainty suspends admission within the original
	// confirmed lease. It does not prove revocation or permit fresh enrollment.
	return errors.Is(err, context.DeadlineExceeded) || errors.As(err, &inbox) && (inbox.outcome == messages.OutcomeUnavailable || inbox.outcome == messages.OutcomeUnknown)
}

type agentPresencePolicy struct {
	beforeAnnounce func(context.Context) error
	hold           func(context.Context, wire.ApplicationPresence) (time.Time, wire.ApplicationChange, error)
	interfaces     func() []wire.ApplicationInterface
	routingChanged <-chan struct{}
	admission      *agentToolAdmission
	now            func() time.Time
	after          func(time.Duration) <-chan time.Time
	// cadence starts the renewal cadence of a presence no Hold keeps and
	// returns its stop. Nil starts none.
	cadence func() (<-chan time.Time, func())
	// readmit marks a presence the connection supervisor owns. Every loss
	// suspends tools and returns to the supervisor, which admits the same
	// context again; no loss ends the MCP server. A recoverable loss leaves the
	// old lease to lapse; a refused one, or the end of the connection,
	// withdraws it.
	readmit bool
	// instance receives each admitted instance before tools are confirmed, so
	// no tool call can run against the previous instance.
	instance func(string)
}

// agentAnnounceOutcomeError is a non-applied Announce outcome.
type agentAnnounceOutcomeError struct {
	outcome wire.ApplicationOutcome
	renewal bool
}

func (e *agentAnnounceOutcomeError) Error() string {
	if e.renewal {
		return fmt.Sprintf("agent presence renewal announce: %s; exact lease lost", e.outcome.String())
	}
	return fmt.Sprintf("agent presence: %s", e.outcome.String())
}

// errAgentPresenceLost wraps a loss after which the same process and MCP
// connection may admit the same context again.
type errAgentPresenceLost struct{ cause error }

func (e *errAgentPresenceLost) Error() string { return "agent presence lost: " + e.cause.Error() }
func (e *errAgentPresenceLost) Unwrap() error { return e.cause }

// agentPresenceFinal reports a loss that re-admission must not retry: the
// process is ending, or the runtime's enrollment verdict refuses this
// connection. The verdicts are InboxOpen or InboxOpenChat answering forbidden
// or ended, and Announce answering forbidden. Transport, decode and service
// errors, an untrusted server, resolution failures and every other outcome
// are losses the supervisor admits again.
func agentPresenceFinal(ctx context.Context, err error) bool {
	if ctx.Err() != nil {
		return true
	}
	var terminal *agentPresenceTerminalError
	if errors.As(err, &terminal) {
		return true
	}
	var inbox *agentInboxOutcomeError
	// held is decided by the caller after one lease length, never here.
	if errors.As(err, &inbox) && (inbox.outcome == messages.OutcomeForbidden || inbox.outcome == messages.OutcomeEnded) {
		return true
	}
	var announce *agentAnnounceOutcomeError
	return errors.As(err, &announce) && announce.outcome == wire.ApplicationOutcomeForbidden
}

// agentPresenceInvalid reports an invalid answer to Announce, InboxOpen or
// InboxOpenChat: malformed input that repeats until one side's build changes,
// retried slowly as version skew is (ruling 2026-11-26, 2).
func agentPresenceInvalid(err error) bool {
	var inbox *agentInboxOutcomeError
	var announce *agentAnnounceOutcomeError
	return errors.As(err, &inbox) && inbox.outcome == messages.OutcomeInvalid || errors.As(err, &announce) && announce.outcome == wire.ApplicationOutcomeInvalid
}

// agentPresenceVerdict names a final verdict in the lifecycle cause
// vocabulary.
func agentPresenceVerdict(err error) string {
	var announce *agentAnnounceOutcomeError
	if errors.As(err, &announce) && announce.outcome == wire.ApplicationOutcomeForbidden {
		return "announce_forbidden"
	}
	if errors.As(err, &announce) && announce.outcome == wire.ApplicationOutcomeUnavailable {
		return "announce_unavailable"
	}
	if errors.Is(err, errAgentChatContextChanged) {
		return "context_changed"
	}
	return agentLossWord(err)
}

// errAgentChatContextChanged is the runtime binding this connection's chat
// to another context. The connection's own context name no longer reaches it.
var errAgentChatContextChanged = errors.New("native chat context changed; reopen the connection")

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
		return agentPresenceAt(agentStepResolve, fmt.Errorf("Applications: %w", err))
	}
	binding, err := machine.ResolveService(ctx, client.MessagesContract, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		return agentPresenceAt(agentStepResolve, fmt.Errorf("Messages: %w", err))
	}
	policy := agentPresencePolicy{readmit: readmit}
	directoryTransport := directory.Transport()
	// Hold needs a native exit source for the announcing process.
	if watch.ExitsPlatformAPI != "" && directoryTransport.Server != nil && directoryTransport.Dialer == nil {
		hold, err := machine.ResolveService(ctx, client.ApplicationsV3Contract, client.Requirements{Scope: client.ScopeLocal})
		if err != nil {
			// Earlier resolvers can have only the applications@2 endpoint.
			var resolution *client.ResolutionError
			if !errors.As(err, &resolution) {
				return agentPresenceAt(agentStepResolve, fmt.Errorf("Applications Hold: %w", err))
			}
			refusal, _ := resolution.Refusal()
			if refusal != wire.ResolutionStatusIncompatible && refusal != wire.ResolutionStatusUnavailable {
				return agentPresenceAt(agentStepResolve, fmt.Errorf("Applications Hold: %w", err))
			}
		} else {
			if directory.Reference().Endpoint != hold.Reference().Endpoint {
				return agentPresenceAt(agentStepResolve, errors.New("Applications Announce and Hold resolved to different endpoints"))
			}
			policy.hold = hold.HoldPresence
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
	return agentPresenceAttemptWithTicks(ctx, directory, native, application, contextName, ready, status, agentPresencePolicy{readmit: readmit}, nil, beforeWithdraw...)
}

func agentPresenceAttemptWithTicks(ctx context.Context, directory agentPresenceDirectory, native func(context.Context) nativeMessages, application, contextName string, ready func(string), status *messagesInboxStatus, policy agentPresencePolicy, ticks <-chan time.Time, beforeWithdraw ...func()) error {
	if status != nil && (nativecli.AgentApplicationBase(application) == "oa-codex-integration" || nativecli.AgentApplicationBase(application) == "oa-claude-integration" || nativecli.AgentApplicationBase(application) == "oa-opencode-integration" || status.chatReceiver) {
		status.routingMu.Lock()
		status.chatSource = true
		status.routingMu.Unlock()
	}
	step := agentStepInboxOpen
	if status != nil && status.chatReceiver {
		step = agentStepChatInboxOpen
	}
	open := func(ctx context.Context, instance, contextName string) error {
		result, err := status.openContext(ctx, native(ctx), instance, contextName, nil)
		if err != nil {
			return agentPresenceAt(step, err)
		}
		if result.Outcome != messages.OutcomeOpened {
			return agentPresenceAt(step, &agentInboxOutcomeError{outcome: result.Outcome})
		}
		return nil
	}
	policy.cadence = func() (<-chan time.Time, func()) {
		ticker := time.NewTicker(agentPresenceRenewal)
		return ticker.C, ticker.Stop
	}
	if status != nil {
		policy.admission, policy.instance = status.admission, status.setInstance
		if status.chatReceiver && status.chatSourceProof != nil {
			policy.beforeAnnounce = func(ctx context.Context) error {
				// The one source proof of this renewal. The chat inbox open
				// that follows uses the proven source admission without a
				// second runtime call; the runtime checks the source again.
				_, finish, outcome, err := status.chatSourceProof(ctx)
				defer finish()
				if err != nil {
					return agentPresenceAt(agentStepSourceProof, err)
				}
				if outcome != messages.OutcomeOpened {
					return agentPresenceAt(agentStepSourceProof, &agentInboxOutcomeError{outcome: outcome})
				}
				return nil
			}
		}
		if nativecli.AgentApplicationBase(application) == "oa-codex-integration" {
			_, policy.routingChanged = status.receivingPresence()
			policy.interfaces = func() []wire.ApplicationInterface { value, _ := status.receivingPresence(); return value }
		}
	}
	return maintainAgentPresenceWithPolicy(ctx, directory, open, application, contextName, ready, ticks, policy, beforeWithdraw...)
}

var agentReadmitMaxDelay = 30 * time.Second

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
// Retries back off from one second to thirty. A context another holder keeps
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
	admission.supervise()
	delay := agentReadmitFirstDelay
	admitted := false
	var heldSince time.Time
	// The runtime answers InboxOpen forbidden for an instance it does not
	// know, as after a restart between Announce and InboxOpen. An inbox
	// refusal is therefore final only when a fresh attempt confirms it.
	suspect := false
	replacing := false
	var nudge <-chan struct{}
	for ctx.Err() == nil {
		var generation uint64
		if recovery != nil {
			if _, err := source.waitAfterPark(ctx); err != nil {
				return
			}
			generation = recovery.generation()
		}
		err := recoverAgentAttempt(func() error {
			return attempt(ctx, func(instance string) {
				status.setInstance(instance)
				heldSince, delay, suspect = time.Time{}, agentReadmitFirstDelay, false
				if replacing && admission.current() {
					endAgentParkedRecovery(admission)
					replacing = false
				}
				if admitted {
					observeAgentReadmitted(ctx)
				}
				admitted = true
			}, true, nil)
		})
		if ctx.Err() != nil {
			return
		}
		var lost *errAgentPresenceLost
		if errors.As(err, &lost) {
			err = lost.cause
		}
		if err == nil {
			err = errors.New("agent presence ended without a cause")
		}
		if errors.Is(err, errAgentChatLegacyReplaced) {
			// The host's receiver owner starts a new association. Only this
			// retired route ends, so keep the connection's diagnostic live.
			return
		}
		if recovery != nil && errors.Is(err, errChatSourceAdmissionUnavailable) {
			waited, waitErr := source.waitAfterPark(ctx)
			if waitErr != nil {
				return
			}
			if waited {
				// The already-verified generation must not be consumed by
				// an attempt that did not have its admitted source yet.
				continue
			}
		}
		admission.setReady(false)
		admission.noteLoss(err, now())
		observeAgentLoss(ctx, err, status != nil && status.chatReceiver)
		wait := delay
		var inbox *agentInboxOutcomeError
		held := errors.As(err, &inbox) && inbox.outcome == messages.OutcomeHeld
		if held && heldSince.IsZero() {
			heldSince = now()
		} else if !held {
			heldSince = time.Time{}
		}
		var announce *agentAnnounceOutcomeError
		var terminal *agentPresenceTerminalError
		inboxRefusal := errors.As(err, &inbox) && inbox.outcome == messages.OutcomeForbidden && !errors.As(err, &terminal)
		// An Announce forbidden is confirmed the same way (ruling
		// 2026-11-28, 2): one forbidden can come from runtime state a fresh
		// attempt replaces (F53).
		announceRefusal := errors.As(err, &announce) && announce.outcome == wire.ApplicationOutcomeForbidden && !errors.As(err, &terminal)
		ambiguous := inboxRefusal || announceRefusal
		final := agentPresenceFinal(ctx, err)
		switch {
		case recovery != nil && (!final || ambiguous) && (replacing || ambiguous && suspect || agentRuntimeEOF(err)):
			if !admission.recordRefusal(err, false, true) {
				return
			}
			observeAgentParkedRefusal(admission)
			observeCodexReceiving(ctx, "binding_unavailable", "", "")
			if !waitAgentRuntimeReplacement(ctx, recovery, generation) {
				// A closed recovery source does not close host stdio or make
				// a timer a substitute for verified generation evidence.
				<-ctx.Done()
				return
			}
			replacing, suspect = true, false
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
			admission.refuse(err, true)
			parkAgentConnection(ctx, err)
			<-ctx.Done()
			return
		case agentVersionSkew(err) || agentPresenceInvalid(err) || held && now().Sub(heldSince) > agentPresenceLease:
			admission.refuse(err, false)
			wait = agentPresenceRefusedRetry
			// Any loss other than a refusal clears the suspicion (ruling
			// 2026-11-28, 2).
			suspect = false
		default:
			suspect = false
			if delay *= 2; delay > agentReadmitMaxDelay {
				delay = agentReadmitMaxDelay
			}
			// A tool call waiting for re-admission keeps retries short and
			// starts the next one at once.
			wait = admission.retryDelay(wait)
			nudge = admission.wanted()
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

// agentVersionSkew reports a runtime answer this helper's generated decoder
// refuses as an unknown field: the runtime is newer than this helper's copy.
// It does not pass with retries; only an updated connection fixes it.
func agentVersionSkew(err error) bool {
	var message *messages.Refusal
	var service *wire.Refusal
	var directory *applications.Refusal
	switch {
	case errors.As(err, &message):
		return message.Word == "unknown_field"
	case errors.As(err, &service):
		return service.Word == "unknown_field"
	case errors.As(err, &directory):
		return directory.Word == "unknown_field"
	}
	return false
}

// recoverAgentAttempt turns a panic inside one presence attempt into an
// ordinary loss, so the supervisor retries it.
func recoverAgentAttempt(attempt func() error) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			reportAgentPanic("presence", recovered)
			err = fmt.Errorf("agent presence panic: %v", recovered)
		}
	}()
	return attempt()
}

func maintainAgentPresence(ctx context.Context, directory agentPresenceDirectory, open agentInboxOpen, application, contextName string, ready func(string), ticks <-chan time.Time, beforeWithdraw ...func()) (result error) {
	return maintainAgentPresenceWithPolicy(ctx, directory, open, application, contextName, ready, ticks, agentPresencePolicy{}, beforeWithdraw...)
}

func maintainAgentPresenceWithPolicy(ctx context.Context, directory agentPresenceDirectory, open agentInboxOpen, application, contextName string, ready func(string), ticks <-chan time.Time, policy agentPresencePolicy, beforeWithdraw ...func()) (result error) {
	if directory == nil || open == nil || application == "" || contextName == "" {
		return errors.New("agent presence requires an application, context and native receiving")
	}
	presence := wire.ApplicationPresence{Application: application, LeaseMs: agentPresenceLease.Milliseconds(),
		Contexts: []wire.ApplicationContext{{Name: contextName}}}
	if policy.interfaces != nil {
		presence.Interfaces = policy.interfaces()
	}
	if policy.now == nil {
		policy.now = time.Now
	}
	if policy.after == nil {
		policy.after = time.After
	}
	// Each call runs until the end of the lease it protects: the new lease
	// for the first admission, the current confirmed lease for a renewal. The
	// caller's departure at that deadline ends the runtime's work on the call.
	lease := time.Duration(presence.LeaseMs) * time.Millisecond
	submitted := policy.now()
	deadline := submitted.Add(lease)
	if err := policy.admission.finalError(); err != nil {
		return err
	}
	call, cancel := context.WithDeadline(ctx, deadline)
	if policy.beforeAnnounce != nil {
		if err := policy.beforeAnnounce(call); err != nil {
			cancel()
			return err
		}
	}
	change, err := directory.Announce(call, presence)
	cancel()
	if err != nil {
		return agentPresenceAt(agentStepAnnounce, err)
	}
	if change.Outcome != wire.ApplicationOutcomeApplied || change.Instance == "" {
		return agentPresenceAt(agentStepAnnounce, &agentAnnounceOutcomeError{outcome: change.Outcome})
	}
	presence.Instance = change.Instance
	defer func() {
		if policy.readmit && !agentPresenceFinal(ctx, result) {
			// Keep the server and admission; tools answer unavailable until
			// the caller opens this context again under a new instance.
			policy.admission.setReady(false)
			result = &errAgentPresenceLost{cause: result}
			// The old lease is left to lapse rather than withdrawn: a
			// withdraw reads to senders as receiver_withdrawn, the chat
			// closing, while this connection is re-admitting. The runtime
			// records the lapse, and the reopened inbox replaces it.
			return
		}
		if policy.readmit {
			// A refused admission or the end of the connection withdraws
			// this instance. The supervisor owns the connection: it keeps
			// the server, and the stdio owner records the process end.
			policy.admission.setReady(false)
		} else {
			// Record the initiating presence loss before local cancellation
			// closes stdio. Normal server completion has already recorded
			// its own cause.
			observeAgentDiagnostic(ctx, "presence_end", result)
			policy.admission.retire()
		}
		// The dedicated MCP caller cancels and joins its server before this
		// exact receiving association is withdrawn. Existing callers omit it.
		for _, stop := range beforeWithdraw {
			if stop != nil {
				stop()
			}
		}
		// The withdrawal ends the lease it releases; after that lease the
		// runtime has let the instance lapse.
		cleanup, done := context.WithDeadline(context.Background(), deadline)
		defer done()
		withdrawn, err := directory.Withdraw(cleanup, application, presence.Instance)
		if err == nil && withdrawn.Outcome != wire.ApplicationOutcomeApplied && withdrawn.Outcome != wire.ApplicationOutcomeStale {
			err = fmt.Errorf("agent withdrawal: %s", withdrawn.Outcome.String())
		}
		if err != nil {
			result = errors.Join(result, fmt.Errorf("agent presence cleanup: %w", err))
		}
	}()
	call, cancel = context.WithDeadline(ctx, deadline)
	err = open(call, presence.Instance, contextName)
	cancel()
	if err != nil {
		return agentPresenceOpenError(err)
	}
	if !policy.now().Before(deadline) {
		return agentPresenceAt(agentStepLeaseExpired, errors.New("initial admission exceeded lease"))
	}
	if policy.instance != nil {
		policy.instance(presence.Instance)
	}
	policy.admission.confirm(deadline)
	type holdResult struct {
		change wire.ApplicationChange
		err    error
	}
	var held chan holdResult
	if policy.hold != nil {
		// Hold has independent custody. The runtime keeps the instance until
		// this process exits or the Hold's connection closes, and answers the
		// Hold at once when announce authority is removed. While it waits the
		// admission needs no renewal: each tool call proves its inbox afresh,
		// and a routing change or a waiting tool call renews on demand.
		holdCtx, stopHold := context.WithCancel(ctx)
		done := make(chan struct{})
		held = make(chan holdResult, 1)
		go func(results chan<- holdResult, original wire.ApplicationPresence) {
			defer close(done)
			_, change, err := policy.hold(holdCtx, original)
			results <- holdResult{change: change, err: err}
		}(held, presence)
		policy.admission.setHeld(true)
		defer func() {
			stopHold()
			<-done
			policy.admission.setHeld(false)
		}()
	}
	if ready != nil {
		ready(presence.Instance)
	}
	// Without a Hold the lease ends unless renewed on the cadence.
	var renewals <-chan time.Time
	stopRenewals := func() {}
	defer func() { stopRenewals() }()
	renewOnCadence := func() {
		if ticks == nil && policy.cadence != nil {
			ticks, stopRenewals = policy.cadence()
		}
		renewals = ticks
	}
	var retry <-chan time.Time
	var expiry <-chan time.Time
	if held == nil {
		renewOnCadence()
		if policy.admission != nil {
			expiry = policy.after(deadline.Sub(policy.now()))
		}
	}
	expired := func() error {
		return agentPresenceAt(agentStepLeaseExpired, errors.New("confirmed lease expired"))
	}
	for {
		routingChanged := false
		select {
		case <-ctx.Done():
			return ctx.Err()
		case result := <-held:
			held = nil
			if ctx.Err() != nil {
				return ctx.Err()
			}
			var service *applications.ServiceError
			older := errors.As(result.err, &service) && service.Code == applications.ServiceErrorCodeUnknownMethod
			atLimit := result.err == nil && result.change.Outcome == wire.ApplicationOutcomeUnavailable &&
				result.change.Reason == "hold_limit" && result.change.Instance == ""
			if older || atLimit {
				// This runtime holds no instance for the caller: renew now and
				// then on the cadence, within the lease confirmed last.
				policy.admission.setHeld(false)
				renewOnCadence()
				if policy.admission != nil {
					expiry = policy.after(deadline.Sub(policy.now()))
				}
				break
			}
			if result.err != nil {
				return agentPresenceAt(agentStepAnnounce, result.err)
			}
			return agentPresenceAt(agentStepAnnounce, &agentAnnounceOutcomeError{outcome: result.change.Outcome, renewal: true})
		case <-policy.routingChanged:
			routingChanged = true
		case <-expiry:
			return expired()
		case <-retry:
			retry = nil
		case <-policy.admission.wanted():
			// A tool call waits for re-admission: renew now, unless this
			// admission is current and renews on its usual tick.
			if retry == nil && policy.admission.current() {
				continue
			}
			retry = nil
		case _, ok := <-renewals:
			if !ok {
				return errors.New("agent presence renewal ended")
			}
			if retry != nil {
				continue
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if held != nil {
			// A held instance has no lease end; this renewal runs for one
			// lease length.
			deadline = policy.now().Add(lease)
		}
		if !policy.now().Before(deadline) {
			return expired()
		}
		generation := policy.admission.version()
		if policy.interfaces != nil {
			presence.Interfaces = policy.interfaces()
		}
		submitted = policy.now()
		if err := policy.admission.finalError(); err != nil {
			return err
		}
		call, cancel := context.WithDeadline(ctx, deadline)
		if policy.beforeAnnounce != nil {
			if err := policy.beforeAnnounce(call); err != nil {
				cancel()
				return err
			}
		}
		if held == nil || routingChanged {
			change, err := directory.Announce(call, presence)
			if err != nil {
				cancel()
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return agentPresenceAt(agentStepAnnounce, err)
			}
			if change.Outcome != wire.ApplicationOutcomeApplied || change.Instance != presence.Instance {
				cancel()
				return agentPresenceAt(agentStepAnnounce, &agentAnnounceOutcomeError{outcome: change.Outcome, renewal: true})
			}
		}
		err = open(call, presence.Instance, contextName)
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if policy.admission != nil && errors.Is(err, errMessagesInboxStatusUnknown) {
				// A person's explicit Open on this instance has not been
				// reconciled; renewal waits for it within this lease.
				policy.admission.setReady(false)
				retry = policy.after(policy.admission.retryDelay(agentPresenceRetryDelay))
				continue
			}
			return agentPresenceOpenError(err)
		}
		// Only a fresh InboxOpen proves the original service-pinned
		// enrollment and can extend the confirmed Messages deadline.
		if !policy.now().Before(deadline) {
			return expired()
		}
		nextDeadline := submitted.Add(lease)
		if !policy.admission.confirmVersion(nextDeadline, generation) {
			retry = policy.after(policy.admission.retryDelay(agentPresenceRetryDelay))
			continue
		}
		deadline = nextDeadline
		if policy.admission != nil && held == nil {
			expiry = policy.after(deadline.Sub(policy.now()))
		}
		observeAgentEstablished(ctx)
	}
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
