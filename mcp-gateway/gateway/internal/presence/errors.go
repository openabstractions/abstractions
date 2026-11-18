// Package presence holds one chat's presence with OA: the inbox it opens, its readmission after OA
// restarts, and the closed vocabulary its losses and ends are recorded in.
package presence

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// InboxOutcomeError is an inbox call's non-success outcome, with the
// runtime's reason word when it gave one.
type InboxOutcomeError struct {
	Outcome messages.Outcome
	Reason  string
}

func (e *InboxOutcomeError) Error() string { return "agent inbox: " + e.Outcome.String() }

// TerminalError ends presence: the helper does not retry it.
type TerminalError struct{ Cause error }

func (e *TerminalError) Error() string { return e.Cause.Error() }
func (e *TerminalError) Unwrap() error { return e.Cause }

// The presence steps a loss is attributed to.
const (
	StepResolve       = "resolve"
	StepSourceProof   = "source_proof"
	StepAnnounce      = "announce"
	StepInboxOpen     = "inbox_open"
	StepChatInboxOpen = "chat_inbox_open"
	StepLeaseExpired  = "lapsed"
)

// ValidStep reports whether step is one of the presence steps.
func ValidStep(step string) bool {
	switch step {
	case StepResolve, StepSourceProof, StepAnnounce, StepInboxOpen, StepChatInboxOpen, StepLeaseExpired:
		return true
	}
	return false
}

// StepError names the presence step an error came from.
type StepError struct {
	Step  string
	Cause error
}

func (e *StepError) Error() string {
	return "agent presence " + strings.ReplaceAll(e.Step, "_", " ") + ": " + e.Cause.Error()
}
func (e *StepError) Unwrap() error { return e.Cause }

// At attributes err to step unless it already names one.
func At(step string, err error) error {
	if err == nil {
		return nil
	}
	var named *StepError
	if errors.As(err, &named) {
		return err
	}
	return &StepError{Step: step, Cause: err}
}

// OpenError attributes an inbox open failure; a cancellation stays as it is.
func OpenError(err error) error {
	if errors.Is(err, context.Canceled) {
		return err
	}
	return At(StepInboxOpen, err)
}

// Step is the step err is attributed to, or empty.
func Step(err error) string {
	var step *StepError
	if errors.As(err, &step) {
		return step.Step
	}
	return ""
}

// Transient reports a loss presence retries soon.
func Transient(err error) bool {
	var inbox *InboxOutcomeError
	return errors.Is(err, context.DeadlineExceeded) || errors.As(err, &inbox) && (inbox.Outcome == messages.OutcomeUnavailable || inbox.Outcome == messages.OutcomeUnknown)
}

// AnnounceOutcomeError is an Announce call's non-success outcome; Renewal marks a lost renewal.
type AnnounceOutcomeError struct {
	Outcome wire.ApplicationOutcome
	Renewal bool
	// Reason is the runtime's word for the outcome, for the log.
	Reason string
}

func (e *AnnounceOutcomeError) Error() string {
	if e.Renewal {
		return fmt.Sprintf("agent presence renewal announce: %s; exact lease lost", e.Outcome.String())
	}
	return fmt.Sprintf("agent presence: %s", e.Outcome.String())
}

// LostError is a presence loss the connection recovers from.
type LostError struct{ Cause error }

func (e *LostError) Error() string { return "agent presence lost: " + e.Cause.Error() }
func (e *LostError) Unwrap() error { return e.Cause }

// ErrContextChanged ends presence when the chat's native context changes.
var ErrContextChanged = errors.New("native chat context changed; reopen the connection")

// Final reports an error presence does not retry.
func Final(ctx context.Context, err error) bool {
	if ctx.Err() != nil {
		return true
	}
	var terminal *TerminalError
	if errors.As(err, &terminal) {
		return true
	}
	var inbox *InboxOutcomeError
	if errors.As(err, &inbox) && (inbox.Outcome == messages.OutcomeForbidden || inbox.Outcome == messages.OutcomeEnded) {
		return true
	}
	var announce *AnnounceOutcomeError
	return errors.As(err, &announce) && announce.Outcome == wire.ApplicationOutcomeForbidden
}

// Invalid reports an inbox or announce refusal for an invalid request.
func Invalid(err error) bool {
	var inbox *InboxOutcomeError
	var announce *AnnounceOutcomeError
	return errors.As(err, &inbox) && inbox.Outcome == messages.OutcomeInvalid || errors.As(err, &announce) && announce.Outcome == wire.ApplicationOutcomeInvalid
}

// ValidInboxCause reports whether word is a messages outcome.
func ValidInboxCause(word string) bool {
	_, ok := messages.ParseOutcome(word)
	return ok
}

// LossWord classifies an end or a loss in the closed cause vocabulary. Error text, which may carry
// paths or service detail, is never recorded.
func LossWord(err error) string {
	switch {
	case err == nil:
		return "completed"
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.Is(err, io.EOF):
		return "eof"
	}
	var outcome *InboxOutcomeError
	if errors.As(err, &outcome) {
		if word := outcome.Outcome.String(); ValidInboxCause(word) {
			return "inbox_" + word
		}
	}
	return "error"
}

// Verdict is the cause word of a presence end.
func Verdict(err error) string {
	var announce *AnnounceOutcomeError
	if errors.As(err, &announce) && announce.Outcome == wire.ApplicationOutcomeForbidden {
		return "announce_forbidden"
	}
	if errors.As(err, &announce) && announce.Outcome == wire.ApplicationOutcomeUnavailable {
		return "announce_unavailable"
	}
	if errors.Is(err, ErrContextChanged) {
		return "context_changed"
	}
	return LossWord(err)
}

// RoutingContext is the form of a chat's routing context name.
var RoutingContext = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// LegacyReplacement is the context that replaces a legacy chat-<digest> context, or empty.
func LegacyReplacement(old string) string {
	digest, ok := strings.CutPrefix(old, "chat-")
	if !ok || len(digest) != 48 || strings.Trim(digest, "0123456789abcdef") != "" {
		return ""
	}
	sum := sha256.Sum256([]byte("oa-messages-legacy-replacement@1\x00" + old))
	return "chat-" + hex.EncodeToString(sum[:24])
}

// RefusalReason is the runtime's reason word for an announce outcome in
// err, or empty.
func RefusalReason(err error) string {
	var announce *AnnounceOutcomeError
	if errors.As(err, &announce) {
		return announce.Reason
	}
	var inbox *InboxOutcomeError
	if errors.As(err, &inbox) {
		return inbox.Reason
	}
	return ""
}
