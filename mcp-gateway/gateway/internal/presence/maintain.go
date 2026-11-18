package presence

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
)

func (p Policy) lease() time.Duration {
	if p.Lease != nil {
		return p.Lease()
	}
	return 30 * time.Second
}

func (p Policy) retryDelay() time.Duration {
	if p.RetryDelay != nil {
		return p.RetryDelay()
	}
	return 10 * time.Second
}

// Directory is implemented by the existing authenticated
// Applications client. Names are routing metadata; the service checks the
// caller's native account, program, session and kept agent enrollment.
type Directory interface {
	Announce(context.Context, wire.ApplicationPresence) (wire.ApplicationChange, error)
	Withdraw(context.Context, string, string) (wire.ApplicationChange, error)
}

// InboxOpen forwards the retained instance/context to Messages.InboxOpen.
// Its adapter accepts only the generated opened outcome. It grants no rights.
type InboxOpen func(context.Context, string, string) error

type Policy struct {
	// Lease and RetryDelay supply the presence timing; nil uses 30 s and 10 s.
	Lease, RetryDelay func() time.Duration
	// Observe and Established report the presence lifecycle to the helper's
	// diagnostic record. Nil reports nothing.
	Observe        func(context.Context, string, error)
	Established    func(context.Context)
	BeforeAnnounce func(context.Context) error
	Hold           func(context.Context, wire.ApplicationPresence) (time.Time, wire.ApplicationChange, error)
	Interfaces     func() []wire.ApplicationInterface
	RoutingChanged <-chan struct{}
	// InboxChanged re-opens the inbox with the status it carries now, such as
	// a chat's new title. A held instance is not announced again.
	InboxChanged <-chan struct{}
	Admission    *Admission
	Now          func() time.Time
	After        func(time.Duration) <-chan time.Time
	// cadence starts the renewal cadence of a presence no Hold keeps and
	// returns its stop. Nil starts none.
	Cadence func() (<-chan time.Time, func())
	// readmit marks a presence the connection supervisor owns. Every loss
	// suspends tools and returns to the supervisor, which admits the same
	// context again; no loss ends the MCP server. A recoverable loss leaves the
	// old lease to lapse; a refused one, or the end of the connection,
	// withdraws it.
	Readmit bool
	// instance receives each admitted instance before tools are confirmed, so
	// no tool call can run against the previous instance.
	Instance func(string)
}

func Maintain(ctx context.Context, directory Directory, open InboxOpen, application, contextName string, ready func(string), ticks <-chan time.Time, policy Policy, beforeWithdraw ...func()) (result error) {
	if directory == nil || open == nil || application == "" || contextName == "" {
		return errors.New("agent presence requires an application, context and native receiving")
	}
	presence := wire.ApplicationPresence{Application: application, LeaseMs: policy.lease().Milliseconds(),
		Contexts: []wire.ApplicationContext{{Name: contextName}}}
	if policy.Interfaces != nil {
		presence.Interfaces = policy.Interfaces()
	}
	if policy.Now == nil {
		policy.Now = time.Now
	}
	if policy.After == nil {
		policy.After = time.After
	}
	// Each call runs until the end of the lease it protects: the new lease
	// for the first admission, the current confirmed lease for a renewal. The
	// caller's departure at that deadline ends the runtime's work on the call.
	lease := time.Duration(presence.LeaseMs) * time.Millisecond
	submitted := policy.Now()
	deadline := submitted.Add(lease)
	if err := policy.Admission.FinalError(); err != nil {
		return err
	}
	call, cancel := context.WithDeadline(ctx, deadline)
	if policy.BeforeAnnounce != nil {
		if err := policy.BeforeAnnounce(call); err != nil {
			cancel()
			return err
		}
	}
	change, err := directory.Announce(call, presence)
	cancel()
	if err != nil {
		return At(StepAnnounce, err)
	}
	if change.Outcome != wire.ApplicationOutcomeApplied || change.Instance == "" {
		return At(StepAnnounce, &AnnounceOutcomeError{Outcome: change.Outcome, Reason: change.Reason})
	}
	presence.Instance = change.Instance
	defer func() {
		if policy.Readmit && !Final(ctx, result) {
			// Keep the server and admission; tools answer unavailable until
			// the caller opens this context again under a new instance.
			policy.Admission.SetReady(false)
			result = &LostError{Cause: result}
			// The old lease is left to lapse rather than withdrawn: a
			// withdraw reads to senders as receiver_withdrawn, the chat
			// closing, while this connection is re-admitting. The runtime
			// records the lapse, and the reopened inbox replaces it.
			return
		}
		if policy.Readmit {
			// A refused admission or the end of the connection withdraws
			// this instance. The supervisor owns the connection: it keeps
			// the server, and the stdio owner records the process end.
			policy.Admission.SetReady(false)
		} else {
			// Record the initiating presence loss before local cancellation
			// closes stdio. Normal server completion has already recorded
			// its own cause.
			if policy.Observe != nil {
				policy.Observe(ctx, "presence_end", result)
			}
			policy.Admission.Retire()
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
		cleanup, done := context.WithDeadline(context.WithoutCancel(ctx), deadline)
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
		return OpenError(err)
	}
	if !policy.Now().Before(deadline) {
		return At(StepLeaseExpired, errors.New("initial admission exceeded lease"))
	}
	if policy.Instance != nil {
		policy.Instance(presence.Instance)
	}
	policy.Admission.Confirm(deadline)
	type holdResult struct {
		change wire.ApplicationChange
		err    error
	}
	var held chan holdResult
	if policy.Hold != nil {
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
			_, change, err := policy.Hold(holdCtx, original)
			results <- holdResult{change: change, err: err}
		}(held, presence)
		policy.Admission.SetHeld(true)
		defer func() {
			stopHold()
			<-done
			policy.Admission.SetHeld(false)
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
		if ticks == nil && policy.Cadence != nil {
			ticks, stopRenewals = policy.Cadence()
		}
		renewals = ticks
	}
	var retry <-chan time.Time
	var expiry <-chan time.Time
	if held == nil {
		renewOnCadence()
		if policy.Admission != nil {
			expiry = policy.After(deadline.Sub(policy.Now()))
		}
	}
	expired := func() error {
		return At(StepLeaseExpired, errors.New("confirmed lease expired"))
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
				policy.Admission.SetHeld(false)
				renewOnCadence()
				if policy.Admission != nil {
					expiry = policy.After(deadline.Sub(policy.Now()))
				}
				break
			}
			if result.err != nil {
				return At(StepAnnounce, result.err)
			}
			return At(StepAnnounce, &AnnounceOutcomeError{Outcome: result.change.Outcome, Renewal: true, Reason: result.change.Reason})
		case <-policy.RoutingChanged:
			routingChanged = true
		case <-policy.InboxChanged:
		case <-expiry:
			return expired()
		case <-retry:
			retry = nil
		case <-policy.Admission.Wanted():
			// A tool call waits for re-admission: renew now, unless this
			// admission is current and renews on its usual tick.
			if retry == nil && policy.Admission.Current() {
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
			deadline = policy.Now().Add(lease)
		}
		if !policy.Now().Before(deadline) {
			return expired()
		}
		generation := policy.Admission.Version()
		if policy.Interfaces != nil {
			presence.Interfaces = policy.Interfaces()
		}
		submitted = policy.Now()
		if err := policy.Admission.FinalError(); err != nil {
			return err
		}
		call, cancel := context.WithDeadline(ctx, deadline)
		if policy.BeforeAnnounce != nil {
			if err := policy.BeforeAnnounce(call); err != nil {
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
				return At(StepAnnounce, err)
			}
			if change.Outcome != wire.ApplicationOutcomeApplied || change.Instance != presence.Instance {
				cancel()
				return At(StepAnnounce, &AnnounceOutcomeError{Outcome: change.Outcome, Renewal: true, Reason: change.Reason})
			}
		}
		err = open(call, presence.Instance, contextName)
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if policy.Admission != nil && errors.Is(err, ErrStatusUnknown) {
				// A person's explicit Open on this instance has not been
				// reconciled; renewal waits for it within this lease.
				policy.Admission.SetReady(false)
				retry = policy.After(policy.Admission.RetryDelay(policy.retryDelay()))
				continue
			}
			return OpenError(err)
		}
		// Only a fresh InboxOpen proves the original service-pinned
		// enrollment and can extend the confirmed Messages deadline.
		if !policy.Now().Before(deadline) {
			return expired()
		}
		nextDeadline := submitted.Add(lease)
		if !policy.Admission.ConfirmVersion(nextDeadline, generation) {
			retry = policy.After(policy.Admission.RetryDelay(policy.retryDelay()))
			continue
		}
		deadline = nextDeadline
		if policy.Admission != nil && held == nil {
			expiry = policy.After(deadline.Sub(policy.Now()))
		}
		if policy.Established != nil {
			policy.Established(ctx)
		}
	}
}

// ErrStatusUnknown is an inbox status no explicit Open has reconciled yet.
var ErrStatusUnknown = errors.New("messages: inbox status is unknown; explicit Open reconciliation required")
