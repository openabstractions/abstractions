package presence

import (
	"context"
	"errors"
	"sync"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-identity/listen"
)

// Admission is the helper's local gate over its chat's admission. It supplies
// no authority: uncertainty suspends ordinary tools, and explicit Open keeps
// its service-side original-binding proof.

// lease is one presence lease, and firstDelay the first re-admission delay.
func (a *Admission) lease() time.Duration {
	if a.Lease != nil {
		return a.Lease()
	}
	return 30 * time.Second
}

func (a *Admission) firstDelay() time.Duration {
	if a.FirstDelay != nil {
		return a.FirstDelay()
	}
	return time.Second
}

// plainAfter is how long tools answer the generic reconnecting sentence
// before they name the cause, so an outage that lasts, such as a core
// reinstall, is named rather than called reconnecting.
func (a *Admission) plainAfter() time.Duration {
	if a.PlainAfter != nil {
		if after := a.PlainAfter(); after > 0 {
			return after
		}
	}
	return 10 * time.Second
}

// This local gate supplies no authority. Uncertainty suspends ordinary tools;
// explicit Open retains its service-atomic original-binding proof and effect.
type Admission struct {
	// Lease and FirstDelay supply the presence owner's timing; nil uses 30 s and 1 s.
	Lease, FirstDelay func() time.Duration
	// PlainAfter is how long a lost chat's tools answer the generic
	// reconnecting sentence before they name the cause; nil or zero uses 10 s.
	PlainAfter func() time.Duration
	// OnFinal observes a final refusal, once it is recorded.
	OnFinal    func(error)
	mu         sync.Mutex
	ready      bool
	closed     bool
	generation uint64
	deadline   time.Time
	active     map[*byte]toolCall
	// admitted records a first confirmation; lost and refused name why tools
	// answer unavailable now. None of them ends the MCP connection.
	admitted bool
	lost     error
	refused  error
	// final marks a refusal that lasts for this connection: the person's
	// enrollment no longer admits it, because the person revoked the
	// direction. Nothing re-admits it, not even a later enrollment.
	final bool
	// parked suspends tools until the presence owner confirms a fresh
	// admission after a verified change of runtime generation.
	parked bool
	// supervised marks an admission a presence supervisor keeps renewing; its
	// tool calls wait briefly for re-admission. confirmed is closed and
	// replaced at each confirmation.
	supervised bool
	confirmed  chan struct{}
	// held marks a confirmed admission whose instance a process-bound
	// runtime Hold keeps. The runtime ends it when this process exits or its
	// connection closes and answers the Hold at once on revocation, so the
	// admission needs no renewal and has no lease end while held.
	held bool
	// waiters counts tool calls waiting for re-admission. While any waits,
	// the presence owner retries at its first re-admission delay instead of
	// its slow cadence, and want asks it to try at once.
	waiters int
	want    chan struct{}
	// cause is the last presence loss of a supervised connection and
	// lostSince when re-admission started failing; a confirmation clears
	// both. A long outage names cause in tool refusals.
	cause     error
	lostSince time.Time
}

// NoteLoss records why a supervised presence attempt failed.
func (a *Admission) NoteLoss(err error, now time.Time) {
	if a == nil || err == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.cause = err
	if a.lostSince.IsZero() {
		a.lostSince = now
	}
}

// TimerAt fires at until.
func TimerAt(until time.Time) (<-chan time.Time, func()) {
	timer := time.NewTimer(time.Until(until))
	return timer.C, func() { timer.Stop() }
}

// Wanted signals that a tool call waits for re-admission.
func (a *Admission) Wanted() <-chan struct{} {
	if a == nil {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.want == nil {
		a.want = make(chan struct{}, 1)
	}
	return a.want
}

// RetryDelay is the presence owner's next retry delay: normal, or the first
// re-admission delay while a tool call waits.
func (a *Admission) RetryDelay(normal time.Duration) time.Duration {
	if a == nil {
		return normal
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.waiters > 0 {
		return min(normal, a.firstDelay())
	}
	return normal
}

// Current reports a confirmed admission within its lease.
func (a *Admission) Current() bool {
	if a == nil {
		return true
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.ready && a.withinLocked(time.Now())
}

// withinLocked reports whether now is inside the confirmed admission: before
// its lease end, or at any time while a runtime Hold keeps it.
func (a *Admission) withinLocked(now time.Time) bool {
	return a.held || now.Before(a.deadline)
}

// Budget is the end of one call that runs within this admission: the
// confirmed lease end, or one lease length from now while a Hold keeps it.
func (a *Admission) Budget() time.Time {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.held {
		return time.Now().Add(a.lease())
	}
	return a.deadline
}

// SetHeld records whether a process-bound runtime Hold keeps this admission.
func (a *Admission) SetHeld(held bool) {
	if a == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.held = held
}

func (a *Admission) Supervise() {
	if a == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.supervised = true
}

// Await waits until admission is current, deadline, or ctx. It
// reports false at once when waiting cannot help: an unsupervised gate, the
// end of the connection or a refused admission.
func (a *Admission) Await(ctx context.Context, deadline time.Time) bool {
	if a == nil {
		return false
	}
	counted := false
	defer func() {
		if counted {
			a.mu.Lock()
			a.waiters--
			a.mu.Unlock()
		}
	}()
	for {
		if ctx.Err() != nil {
			return false
		}
		a.mu.Lock()
		if !a.supervised || a.closed || a.refused != nil {
			a.nudgeParkedLocked()
			a.mu.Unlock()
			return false
		}
		if a.ready && a.withinLocked(time.Now()) {
			a.mu.Unlock()
			return true
		}
		if a.confirmed == nil {
			a.confirmed = make(chan struct{})
		}
		confirmed := a.confirmed
		if !counted {
			// Ask the presence owner to try now, and keep its retries short
			// while this call waits.
			counted = true
			a.waiters++
			if a.want == nil {
				a.want = make(chan struct{}, 1)
			}
			select {
			case a.want <- struct{}{}:
			default:
			}
		}
		a.mu.Unlock()
		if !time.Now().Before(deadline) {
			return false
		}
		expired, stop := TimerAt(deadline)
		select {
		case <-confirmed:
			stop()
		case <-expired:
			return false
		case <-ctx.Done():
			stop()
			return false
		}
	}
}

type toolCall struct {
	cancel       context.CancelCauseFunc
	explicitOpen bool
}

var ErrSuspended = errors.New("original agent admission temporarily suspended")

type callerKey struct{}

// Caller is the context of the outermost agent call a nested admission carries, or ctx when none is nested.
func Caller(ctx context.Context) context.Context {
	if original, ok := ctx.Value(callerKey{}).(context.Context); ok {
		return original
	}
	return ctx
}

func (a *Admission) Confirm(deadline time.Time) {
	a.ConfirmVersion(deadline, a.Version())
}

func (a *Admission) Version() uint64 {
	if a == nil {
		return 0
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.generation
}

func (a *Admission) ConfirmVersion(deadline time.Time, generation uint64) bool {
	if a == nil {
		return true
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed || a.final || a.generation != generation {
		return false
	}
	a.ready, a.deadline = true, deadline
	a.admitted, a.lost, a.refused = true, nil, nil
	a.parked = false
	a.cause, a.lostSince = nil, time.Time{}
	a.wakeWaiters()
	return true
}

func (a *Admission) SetReady(ready bool) {
	if a == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.ready = ready
	if !ready {
		a.generation++
		for _, call := range a.active {
			// Explicit Open proves its original binding atomically in-service;
			// known uncertainty must leave its requested reconciliation usable.
			if !call.explicitOpen {
				call.cancel(ErrSuspended)
			}
		}
	}
}

// Lose records a definitive admission loss seen by a tool call, for example a
// refused InboxOpen or a broken runtime pipe. It cancels running operations and
// suspends tools; the connection stays open and the presence owner admits the
// same context again. Only the host closing stdio ends a helper.
func (a *Admission) Lose(cause error) {
	if a == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		return
	}
	a.lost = cause
	a.ready = false
	a.generation++
	for _, call := range a.active {
		call.cancel(nil)
	}
}

// Refuse records a loss the presence owner retries only slowly: a refused
// enrollment or a context another holder keeps. Tools name it until a fresh
// admission confirms again.
func (a *Admission) Refuse(cause error, final bool) {
	if a.RecordRefusal(cause, final, false) && final {
		// A final refusal of a current image fences any later handover.
		if a.OnFinal != nil {
			a.OnFinal(cause)
		}
	}
}

func (a *Admission) RecordRefusal(cause error, final, parked bool) bool {
	if a == nil {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed || a.final {
		return false
	}
	a.refused = cause
	a.final = final
	a.parked = parked
	a.ready = false
	a.generation++
	for _, call := range a.active {
		call.cancel(nil)
	}
	a.wakeWaiters()
	return true
}

// WaitAfterPark keeps a dependent receiver with this admission until a new
// generation is admitted or the connection ends. It does not nudge retries.
func (a *Admission) WaitAfterPark(ctx context.Context) (waited bool, err error) {
	if a == nil {
		return false, nil
	}
	for {
		a.mu.Lock()
		if !a.parked || a.closed || a.final {
			a.mu.Unlock()
			return waited, ctx.Err()
		}
		if a.confirmed == nil {
			a.confirmed = make(chan struct{})
		}
		changed := a.confirmed
		a.mu.Unlock()
		waited = true
		select {
		case <-changed:
		case <-ctx.Done():
			return true, ctx.Err()
		}
	}
}

// Hold keeps a call until admission is current, the connection ends
// or is refused for good, or ctx ends. An unsupervised gate has no owner to
// admit it again and answers at once. It waits on each confirmation and
// refusal and does not hurry the presence owner's retries: a long outage
// holds one call instead of repeating short ones, which would fill the
// host's ledger.
func (a *Admission) Hold(ctx context.Context) bool {
	if a == nil {
		return true
	}
	nudged := false
	for {
		a.mu.Lock()
		if a.ready && time.Now().Before(a.deadline) {
			a.mu.Unlock()
			return true
		}
		if !a.supervised || a.closed || a.final {
			a.mu.Unlock()
			return false
		}
		if !nudged {
			// One retry per held call: a refusal that repeats parks again
			// and waits for the next request.
			nudged = a.nudgeParkedLocked()
		}
		if a.confirmed == nil {
			a.confirmed = make(chan struct{})
		}
		changed := a.confirmed
		a.mu.Unlock()
		select {
		case <-changed:
		case <-ctx.Done():
			return false
		}
	}
}

// RefusalReason is the runtime's reason word for the refusal this admission
// rests on, or empty.
func (a *Admission) RefusalReason() string {
	if a == nil {
		return ""
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return RefusalReason(a.refused)
}

// AwaitRetry asks a parked admission's owner to try again now and waits for
// that attempt's answer, deadline or ctx. It reports whether admission is
// current.
func (a *Admission) AwaitRetry(ctx context.Context, deadline time.Time) bool {
	if a == nil {
		return false
	}
	a.mu.Lock()
	if a.ready && a.withinLocked(time.Now()) {
		a.mu.Unlock()
		return true
	}
	if !a.nudgeParkedLocked() {
		a.mu.Unlock()
		return false
	}
	if a.confirmed == nil {
		a.confirmed = make(chan struct{})
	}
	answered := a.confirmed
	a.mu.Unlock()
	expired, stop := TimerAt(deadline)
	defer stop()
	select {
	case <-answered:
	case <-expired:
	case <-ctx.Done():
	}
	return a.Current()
}

// nudgeParkedLocked asks a parked presence owner to try admission again
// now. A parked admission rests on a refusal that a later attempt may not
// repeat, and a caller's request is the event that retries it. The caller
// holds mu.
func (a *Admission) nudgeParkedLocked() bool {
	if !a.parked || a.closed || a.final {
		return false
	}
	if a.want == nil {
		a.want = make(chan struct{}, 1)
	}
	select {
	case a.want <- struct{}{}:
	default:
	}
	return true
}

// wakeWaiters releases every awaitAdmission; each rechecks the state. The
// caller holds mu.
func (a *Admission) wakeWaiters() {
	if a.confirmed != nil {
		close(a.confirmed)
		a.confirmed = nil
	}
}

// Lifetime retirement cancels every operation when the stdio connection ends.
func (a *Admission) Retire() bool {
	if a == nil {
		return false
	}
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return false
	}
	a.closed = true
	a.ready = false
	a.generation++
	a.wakeWaiters()
	for _, call := range a.active {
		call.cancel(nil)
	}
	a.mu.Unlock()
	return true
}

// Unavailable states. The connection stays open in every state but ended.
const (
	Connecting   = "connecting"
	Reconnecting = "reconnecting"
	Refused      = "refused"
	Ended        = "ended"
)

// Unavailable names, in plain words, why a tool call is refused now.
func (a *Admission) Unavailable() (state, detail string) {
	if a == nil {
		return Reconnecting, ""
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	switch {
	case a.closed:
		return Ended, "This MCP connection is closing."
	case a.final:
		step := Step(a.refused)
		if !ValidStep(step) {
			step = "admission"
		}
		return Refused, "OpenAbstractions no longer admits this chat (" + Verdict(a.refused) + " at " + step + "). If the person allows this program again in OpenAbstractions, start a new chat or restart the OpenAbstractions MCP server in this app."
	case a.parked:
		return Reconnecting, "OpenAbstractions is waiting for a verified runtime change before reopening this chat. The MCP connection stays open."
	case a.refused != nil && Invalid(a.refused):
		return Refused, "OpenAbstractions refused this connection's request as invalid input (" + LossWord(a.refused) + "); this connection and OpenAbstractions differ in version. OA tries again every few minutes; update the connection in OpenAbstractions."
	case a.refused != nil && VersionSkew(a.refused):
		return Refused, "OpenAbstractions was updated and this connection is older. Update the connection in OpenAbstractions, then reconnect OpenAbstractions in this app."
	case a.refused != nil:
		return Refused, "OpenAbstractions does not admit this chat's inbox right now (" + LossWord(a.refused) + "). OA tries again every few minutes. If this continues, reconnect OpenAbstractions in this app."
	case a.cause != nil && !a.lostSince.IsZero() && time.Since(a.lostSince) >= a.plainAfter():
		state := Reconnecting
		if !a.admitted {
			state = Connecting
		}
		return state, ReconnectCause(a.cause)
	case !a.admitted:
		return Connecting, "OpenAbstractions is connecting this chat. Try again in a few seconds; the MCP connection stays open."
	default:
		return Reconnecting, "OpenAbstractions is reconnecting this chat. Try again in a few seconds; the MCP connection stays open."
	}
}

func (a *Admission) Begin(ctx context.Context) (context.Context, func(), bool) {
	return a.BeginOriginal(ctx, false)
}

func (a *Admission) BeginOriginal(ctx context.Context, explicitOpen bool) (context.Context, func(), bool) {
	if a == nil {
		return ctx, func() {}, true
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	// Explicit Open may reconcile an unknown status only within a current
	// admission: never after a definitive loss or a refusal.
	if a.closed || a.deadline.IsZero() || !a.ready && (!explicitOpen || a.lost != nil || a.refused != nil) || ctx.Err() != nil || !a.withinLocked(time.Now()) {
		return ctx, func() {}, false
	}
	// Nested admission (MCP tool plus owned Watch) retains the actual caller,
	// so local suspension cannot hide a later host-request cancellation.
	call, cancel := context.WithCancelCause(context.WithValue(ctx, callerKey{}, Caller(ctx)))
	key := new(byte)
	if a.active == nil {
		a.active = make(map[*byte]toolCall)
	}
	a.active[key] = toolCall{cancel: cancel, explicitOpen: explicitOpen}
	return call, func() {
		cancel(nil)
		a.mu.Lock()
		delete(a.active, key)
		a.mu.Unlock()
	}, true
}

func (a *Admission) FinalError() error {
	if a == nil {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.final && !a.closed {
		return nil
	}
	cause := a.refused
	if cause == nil {
		cause = a.lost
	}
	if cause == nil {
		cause = errors.New("native admission ended")
	}
	return &TerminalError{Cause: cause}
}

// ReconnectCause says in plain words why re-admission keeps failing and
// what the person does about it.
func ReconnectCause(err error) string {
	var resolution *client.ResolutionError
	var announce *AnnounceOutcomeError
	var inbox *InboxOutcomeError
	switch {
	case errors.Is(err, listen.ErrServerUntrusted):
		return "OpenAbstractions could not confirm the running OpenAbstractions service; an update may have left this connection on an older copy. Reconnect OpenAbstractions in this app."
	case errors.As(err, &resolution) && resolution.Status == client.UpgradeInProgress:
		return "OpenAbstractions is being updated. Try again when the update finishes; the MCP connection stays open."
	case errors.As(err, &resolution) && resolution.Status == client.RuntimeUnavailable:
		return "The OpenAbstractions service is not running or not answering. Start OpenAbstractions or wait for it to restart; this chat reconnects by itself."
	case errors.As(err, &resolution):
		return "OpenAbstractions could not find its Messages service (" + string(resolution.Status) + "). If this continues, reconnect OpenAbstractions in this app."
	case errors.As(err, &announce):
		return "OpenAbstractions answered " + announce.Outcome.String() + " to this chat's connection. If this continues, reconnect OpenAbstractions in this app."
	case errors.As(err, &inbox):
		return "OpenAbstractions answered " + inbox.Outcome.String() + " to this chat's inbox. If this continues, reconnect OpenAbstractions in this app."
	case errors.Is(err, context.DeadlineExceeded):
		return "The OpenAbstractions service did not answer in time; it may be busy. This chat keeps trying to reconnect."
	}
	return "OpenAbstractions has not reconnected this chat (" + LossWord(err) + "). If this continues, reconnect OpenAbstractions in this app."
}

// VersionSkew reports a runtime answer this helper's generated decoder
// refuses as an unknown field: the runtime is newer than this helper's copy.
// It does not pass with retries; only an updated connection fixes it.
func VersionSkew(err error) bool {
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

// AdmissionState is one consistent reading of an Admission.
type AdmissionState struct {
	Ready, Closed, Final, Parked, Admitted, Supervised, Held bool
	// Waiting reports that a tool call has waited for a confirmation.
	Waiting    bool
	Generation uint64
	Deadline   time.Time
	Lost       error
	Refused    error
	Cause      error
	LostSince  time.Time
}

// Snapshot reads the gate's state at once.
func (a *Admission) Snapshot() AdmissionState {
	if a == nil {
		return AdmissionState{}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return AdmissionState{Ready: a.ready, Closed: a.closed, Final: a.final, Parked: a.parked, Admitted: a.admitted, Supervised: a.supervised, Held: a.held, Waiting: a.confirmed != nil, Generation: a.generation, Deadline: a.deadline, Lost: a.lost, Refused: a.refused, Cause: a.cause, LostSince: a.lostSince}
}

// Within reports whether now is inside the confirmed admission this state
// read: before its lease end, or at any time while a runtime Hold keeps it.
func (s AdmissionState) Within(now time.Time) bool {
	return s.Held || now.Before(s.Deadline)
}
