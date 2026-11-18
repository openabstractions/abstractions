package agentconn

import (
	"context"
	"errors"
	"fmt"
	messageswire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	chatpresence "github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/presence"
	"regexp"
	"time"
	"unicode/utf8"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

var hostThreadID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

var observationRecovery = 30 * time.Second

// Only the connection owner supplies this classification while its original
// confirmed lease remains current. It never represents a queue-driver result.
var errReceivingSuspended = errors.New("native receiving suspended within original lease")

// Headers observation authenticates this native caller independently of its
// presence lease. An affirmative refusal ends this run; the connection owner
// confirms it under current admission before declaring the observation final.
var errObservationForbidden = errors.New("inbox observation forbidden; check enrollment and reconnect")

// This private wrapper marks rejection before the CLI driver was invoked.
type queueNotStarted struct{ cause error }

func (e *queueNotStarted) Error() string { return e.cause.Error() }
func (e *queueNotStarted) Unwrap() error { return e.cause }

type receiverQueueError struct{ cause error }

func (e *receiverQueueError) Error() string {
	return "wake turn failed; outcome unknown; no automatic retry"
}
func (e *receiverQueueError) Unwrap() error { return e.cause }

// A binding is supplied by the connection owner, never by model tool arguments.
// Native context and vendor thread are distinct. Hook session_id alone does not
// prove a thread binding, especially for forks and subagents.
type receiverBinding struct {
	context, thread string
	current         func(context.Context) error
	observe         func(string)
}

func (b receiverBinding) note(event string) {
	if b.observe != nil {
		b.observe(event)
	}
}

func (b receiverBinding) check(ctx context.Context) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	// The host supplies its own validated chat and starts the turn itself.
	if !chatpresence.RoutingContext.MatchString(b.context) || b.current == nil {
		return errors.New("receiving requires an owned connection and chat binding")
	}
	return b.current(ctx)
}

// Dispatch carries only the OA pointer. Failure has uncertain effect and ends
// this receiver; no fallback, alternate thread, or automatic retry is admitted.
func (b receiverBinding) dispatch(ctx context.Context, run setupRunner) error {
	if err := b.check(ctx); err != nil {
		return err
	}
	// The wake's ticket is issued when the agent reads the pointer, after the
	// queue; the queue gets the whole lease, within which no second wake is
	// issued. A queue that never returns ends there and the receiver restarts.
	call, cancel := context.WithTimeout(ctx, wakeTicketLease)
	defer cancel()
	began := time.Now()
	result, err := run(call, "", "", nil)
	var notStarted *queueNotStarted
	if errors.As(err, &notStarted) {
		fmt.Fprintf(messagesCauseLog, "OA_CHAT_RECEIVING queue_not_started_cause thread=%s after_ms=%d limit_reached=%t cause=%q\n", b.thread, time.Since(began).Milliseconds(), call.Err() != nil, notStarted.cause.Error())
		return notStarted.cause
	}
	if err != nil || result.Code != 0 || len(result.Diagnostic) != 0 {
		if call.Err() != nil && ctx.Err() == nil {
			fmt.Fprintf(messagesCauseLog, "OA_CHAT_RECEIVING queue_lease_ended thread=%s after_ms=%d\n", b.thread, time.Since(began).Milliseconds())
		}
		return &receiverQueueError{cause: errors.Join(call.Err(), err)}
	}
	err = b.check(ctx)
	if errors.Is(err, errReceivingSuspended) {
		// A positively accepted queue remains consumed across later suspension.
		// The loop records its revision/cooldown before awaiting fresh admission.
		return nil
	}
	if err != nil {
		return &queuedThenLost{cause: err}
	}
	return nil
}

// queuedThenLost is a binding loss observed after an accepted queue. The
// queued revision stays consumed.
type queuedThenLost struct{ cause error }

func (e *queuedThenLost) Error() string { return e.cause.Error() }
func (e *queuedThenLost) Unwrap() error { return e.cause }

// receiverProgress outlives one receiver run within a connection: a
// restarted run keeps its read position.
type receiverProgress struct {
	revision string
}

func runInboxReceiverProgress(ctx context.Context, binding receiverBinding, watch gateway.MessagesWatchBackend, run setupRunner, now func() time.Time, pause func(context.Context, time.Duration) error, progress *receiverProgress) error {
	if watch == nil || run == nil || now == nil || pause == nil || progress == nil {
		return errors.New("receiving dependencies unavailable")
	}
	revision := progress.revision
	waitMs := int64(headersLegacyWaitMs)
	defer func() { progress.revision = revision }()
	var recoveryEnd time.Time
	suspended := func(err error) (bool, error) {
		if !errors.Is(err, errReceivingSuspended) {
			return false, err
		}
		binding.note("recovering_unavailable")
		return true, pause(ctx, time.Second)
	}
	for {
		if err := binding.check(ctx); err != nil {
			if wait, err := suspended(err); wait {
				if err != nil {
					return err
				}
				continue
			}
			binding.note("binding_unavailable")
			return err
		}
		call := ctx
		cancel := func() {}
		if !recoveryEnd.IsZero() {
			remaining := recoveryEnd.Sub(now())
			if remaining <= 0 {
				binding.note("observation_recovery_expired")
				return errors.New("inbox observation recovery expired")
			}
			call, cancel = context.WithTimeout(ctx, remaining)
		} else {
			binding.note("watching")
		}
		page, err := watch.MessagesWatch(call, gateway.MessagesWatchInput{Revision: revision, WaitMs: waitMs})
		callErr := call.Err()
		cancel()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !recoveryEnd.IsZero() && (callErr != nil || !now().Before(recoveryEnd)) {
			binding.note("observation_recovery_expired")
			return errors.New("inbox observation recovery expired")
		}
		if err != nil {
			binding.note("observation_unavailable")
			return err
		}
		if (page.Outcome == messageswire.OutcomeUnavailable || page.Outcome == messageswire.OutcomeUnknown) && page.Context == "" && page.Revision == "" && page.PendingUntilUnixMs == 0 && page.ReplyUntilUnixMs == 0 {
			// This read has no effect to reconcile. Keep the original position and
			// retry only while the exact native/CLI binding still checks current.
			if err := binding.check(ctx); err != nil {
				if wait, err := suspended(err); wait {
					if err != nil {
						return err
					}
					continue
				}
				binding.note("binding_unavailable")
				return err
			}
			if recoveryEnd.IsZero() {
				recoveryEnd = now().Add(observationRecovery)
			}
			binding.note("recovering_" + page.Outcome.String())
			waitMs = 0
			if err := pause(ctx, time.Second); err != nil {
				return err
			}
			continue
		}
		if page.Outcome != messageswire.OutcomePage || !validMessageWake(page.Wake) || page.Context != binding.context || !utf8.ValidString(page.Revision) || len(page.Revision) > 128 || page.PendingUntilUnixMs < 0 || page.ReplyUntilUnixMs < 0 {
			event := "observation_invalid"
			if page.Outcome == messageswire.OutcomeForbidden {
				event = "observation_forbidden"
			}
			if page.Outcome == messageswire.OutcomePage && page.Context != binding.context {
				event = "context_changed"
			}
			binding.note(event)
			if page.Outcome == messageswire.OutcomeForbidden {
				return errObservationForbidden
			}
			return errors.New("inbox observation unavailable")
		}
		binding.note("observed")
		recoveryEnd = time.Time{}
		revision = page.Revision
		waitMs = headersLegacyWaitMs
		// The runtime offers a wake only for a message newer than the chat's
		// recorded wake, and records each one queued, so every offered wake
		// is queued once. A
		// wake into a thread already in a turn is harmless: the agent reads at
		// its next turn.
		if page.Wake != "" {
			if err := binding.dispatch(ctx, run); err != nil {
				if wait, err := suspended(err); wait {
					if err != nil {
						return err
					}
					waitMs = 0
					continue
				}
				var queue *receiverQueueError
				var queued *queuedThenLost
				if !errors.As(err, &queue) && !errors.As(err, &queued) {
					// The queue never started; the restarted run retries this wake.
					binding.note("queue_not_started")
				}
				return err
			}
		}
		// A real parked change or a new session's seed may immediately
		// rearm. Busy, cooldown and older hosts retain their local pace.
		if headers, ok := watch.(*inboxHeaders); ok && headers.rearm && waitMs == headersLegacyWaitMs {
			continue
		}
		// Preserve a finite cadence even when the host returns immediately.
		if err := pause(ctx, time.Second); err != nil {
			return err
		}
	}
}
