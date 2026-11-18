package agentconn

import (
	"context"
	"errors"
	"fmt"
	chatpresence "github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/presence"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// agentToolAdmissionWait is zero in the product: a tool call waits for a
// supervised connection to admit its context again by the gateway's waiting
// rule, the call's wait_ms when given, else the default follow time
// (gateway.AdmissionWait), and never past the call's own deadline. A model
// often retries at once, faster than any outage ends; the wait turns a short
// outage into a slower success and a long one into the reconnecting answer.
// A test sets a bound in place of the default follow time.
var agentToolAdmissionWait time.Duration

type agentAdmissionUntilKey struct{}

// agentAdmissionUntil returns the one deadline every admission wait of this
// tool call shares, the chat receiver's and the connection's own, and the
// context that carries it.
func agentAdmissionUntil(ctx context.Context) (context.Context, time.Time) {
	if until, ok := ctx.Value(agentAdmissionUntilKey{}).(time.Time); ok {
		return ctx, until
	}
	until := time.Now().Add(gateway.AdmissionWait(ctx, agentToolAdmissionWait))
	if deadline, ok := ctx.Deadline(); ok && deadline.Before(until) {
		until = deadline
	}
	return context.WithValue(ctx, agentAdmissionUntilKey{}, until), until
}

// NativeToolUnavailable supplies the gateway's typed refusal text.
func (b *messagesBackend) NativeToolUnavailable() (string, string) {
	if b.status == nil {
		return chatpresence.Reconnecting, ""
	}
	return b.status.admission.Unavailable()
}

func (b *messagesBackend) BeginNativeTool(ctx context.Context, name string) (context.Context, func(), bool) {
	if b.status == nil || b.status.admission == nil {
		return ctx, func() {}, true
	}
	explicitOpen := name == "oa_messages_inbox_open"
	// A supervised connection that is re-admitting its context, or that this
	// call's own proof finds lost, gets one bounded wait in total: the call
	// runs after re-admission rather than answer unavailable at once.
	ctx, until := agentAdmissionUntil(ctx)
	for {
		call, done, ok := b.beginNativeToolOnce(ctx, explicitOpen)
		if ok || !b.status.admission.Await(ctx, until) {
			return call, done, ok
		}
	}
}

type agentNativeFactoryError struct{ cause error }

func (e *agentNativeFactoryError) Error() string { return e.cause.Error() }

func (e *agentNativeFactoryError) Unwrap() error { return e.cause }

func (b *messagesBackend) beginNativeToolOnce(ctx context.Context, explicitOpen bool) (context.Context, func(), bool) {
	call, done, ok := b.status.admission.BeginOriginal(ctx, explicitOpen)
	if !ok {
		return call, done, false
	}
	// Ordinary tools receive a fresh preflight within their existing budget.
	// Explicit Open combines that proof and its requested effect in the service.
	deadline := b.status.admission.Budget()
	if explicitOpen {
		// This sole method performs the original-binding check and its explicit
		// status effect atomically in the service. Do not replay a prior status.
		call, cancel := context.WithDeadline(call, deadline)
		return call, func() { cancel(); done() }, true
	}
	// The proof runs until the end of the lease it confirms.
	proof, cancel := context.WithDeadline(call, deadline)
	c, err := b.native(proof)
	if err != nil {
		err = &agentNativeFactoryError{cause: err}
	}
	if err == nil {
		var out wire.InboxChange
		out, err = b.status.openContext(proof, c, b.inboxInstance(), b.contextName, nil)
		if err == nil && out.Outcome != wire.OutcomeOpened {
			err = &chatpresence.InboxOutcomeError{Outcome: out.Outcome}
		}
	}
	cancel()
	if err != nil || call.Err() != nil {
		if err != nil && !chatpresence.Transient(err) && !errors.Is(err, context.Canceled) && !errors.Is(err, errMessagesInboxStatusUnknown) {
			b.status.admission.Lose(fmt.Errorf("agent tool admission inbox proof: %w", err))
		} else {
			b.status.admission.SetReady(false)
		}
		done()
		return call, func() {}, false
	}
	return call, done, true
}

// agentToolAdmission is the helper's chat admission gate (gateway/presence).
type agentToolAdmission = chatpresence.Admission

// agentReconnectPlainAfter is how long a lost chat's tools answer the generic
// reconnecting sentence before they name the cause.
var agentReconnectPlainAfter = 10 * time.Second

// newAgentToolAdmission returns a gate on this helper's presence timing.
func newAgentToolAdmission() *agentToolAdmission {
	return &agentToolAdmission{
		Lease:      func() time.Duration { return agentPresenceLease },
		FirstDelay: func() time.Duration { return agentReadmitFirstDelay },
		PlainAfter: func() time.Duration { return agentReconnectPlainAfter },
		OnFinal:    observeAgentFinalRefusal,
	}
}
