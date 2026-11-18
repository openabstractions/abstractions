package agentconn

import (
	"context"
	"errors"
	"fmt"
	chatpresence "github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/presence"
	"strings"
	"sync/atomic"
	"time"
	"unicode"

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
	state, detail := b.status.admission.Unavailable()
	if state == chatpresence.Reconnecting || state == chatpresence.Refused || state == chatpresence.Connecting {
		b.status.mu.Lock()
		reason := b.status.refusedReason
		b.status.mu.Unlock()
		if reason == appNotTurnedOnReason || b.status.admission.RefusalReason() == appNotTurnedOnReason {
			return notTurnedOnState, notTurnedOnDetail(hostedTitle())
		}
	}
	return state, detail
}

// awaitTurnOn asks the runtime again while the connection is refused because
// its app is not turned on, and reports whether the app is still not turned
// on. Any other connection answers false at once.
func (b *messagesBackend) awaitTurnOn(ctx context.Context) bool {
	if b.status == nil || b.status.admission.RefusalReason() != appNotTurnedOnReason {
		return false
	}
	ctx, until := agentAdmissionUntil(ctx)
	return !b.status.admission.AwaitRetry(ctx, until) && b.status.admission.RefusalReason() == appNotTurnedOnReason
}

// appNotTurnedOnReason is the runtime's reason word for an inbox refused
// because the caller's app is on this computer and not turned on in this
// account.
const appNotTurnedOnReason = "app:not_turned_on"

// notTurnedOnState is the tool refusal's state while the app is not turned
// on in this account.
const notTurnedOnState = "not_turned_on"

// notTurnedOnDetail is the refusal's detail, naming the app by the title of
// its row on the Apps page.
func notTurnedOnDetail(title string) string {
	return title + " is not turned on in OpenAbstractions yet. Open OpenAbstractions, go to Apps and press Turn on next to " + title + ". This chat continues by itself after that."
}

// applicationTitle is the title of this process's app, from its
// application manifest; the Apps page shows the same title on its row.
var applicationTitle atomic.Pointer[string]

// SetApplicationTitle records the title of this process's app from its
// application manifest, as one line of at most titleRunes runes.
func SetApplicationTitle(title string) {
	title = oneLineTitle(title)
	applicationTitle.Store(&title)
}

// titleRunes is the longest title a sentence names, the Panel's bound for
// one value of an app's section.
const titleRunes = 80

// oneLineTitle drops control and format characters, folds runs of space to
// one and cuts the title to titleRunes runes with an ellipsis.
func oneLineTitle(title string) string {
	title = strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r):
			return ' '
		case unicode.IsControl(r), unicode.Is(unicode.Cf, r):
			return -1
		}
		return r
	}, title)
	title = strings.Join(strings.Fields(title), " ")
	if runes := []rune(title); len(runes) > titleRunes {
		title = string(runes[:titleRunes-1]) + "\u2026"
	}
	return title
}

// hostedTitle is the app's title, or its name when no title was recorded.
func hostedTitle() string {
	if t := applicationTitle.Load(); t != nil && *t != "" {
		return *t
	}
	if h := hosted.Load(); h != nil {
		return h.application
	}
	return "This app"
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
			err = &chatpresence.InboxOutcomeError{Outcome: out.Outcome, Reason: out.Reason}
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

// newChatReceiverAdmission is the gate of one chat's receiver. Its final
// refusal fences the connection's hand-over and leaves the connection's
// first presence to the connection's own outcome.
func newChatReceiverAdmission() *agentToolAdmission {
	admission := newAgentToolAdmission()
	admission.OnFinal = fenceAgentHandover
	return admission
}
