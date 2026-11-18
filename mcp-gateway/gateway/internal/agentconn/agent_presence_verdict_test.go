package agentconn

import (
	"context"
	"errors"
	"fmt"
	chatpresence "github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/presence"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-identity/listen"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// Every error class that carries no enrollment verdict is a loss: the
// supervisor admits the same context again and the helper keeps serving.
// Only the runtime's forbidden or ended answer to InboxOpen or InboxOpenChat,
// and Announce forbidden, end the helper.
func TestAgentPresenceNonVerdictErrorsAreLosses(t *testing.T) {
	classes := map[string]error{
		"transport eof":           io.EOF,
		"transport closed pipe":   io.ErrClosedPipe,
		"transport closed":        net.ErrClosed,
		"deadline":                context.DeadlineExceeded,
		"cancellation":            context.Canceled,
		"decode":                  &messages.Refusal{Word: "bad_string"},
		"dispatch":                messages.DispatchError("mismatched_response"),
		"service":                 &messages.ServiceError{Code: "internal"},
		"untrusted server":        listen.ErrServerUntrusted,
		"factory":                 &agentNativeFactoryError{cause: io.ErrUnexpectedEOF},
		"source unavailable":      errors.Join(errChatSourceAdmissionUnavailable, io.EOF),
		"inbox invalid":           &chatpresence.InboxOutcomeError{Outcome: messages.OutcomeInvalid},
		"inbox unavailable":       &chatpresence.InboxOutcomeError{Outcome: messages.OutcomeUnavailable},
		"inbox unknown":           &chatpresence.InboxOutcomeError{Outcome: messages.OutcomeUnknown},
		"announce invalid":        &chatpresence.AnnounceOutcomeError{Outcome: wire.ApplicationOutcomeInvalid},
		"announce unavailable":    &chatpresence.AnnounceOutcomeError{Outcome: wire.ApplicationOutcomeUnavailable},
		"announce stale":          &chatpresence.AnnounceOutcomeError{Outcome: wire.ApplicationOutcomeStale, Renewal: true},
		"lease expired":           chatpresence.At(chatpresence.StepLeaseExpired, errors.New("confirmed lease expired")),
		"resolution runtime down": &client.ResolutionError{Status: client.RuntimeUnavailable},
		"resolution upgrade":      &client.ResolutionError{Status: client.UpgradeInProgress},
	}
	for _, status := range []string{"unavailable", "forbidden", "not_found", "invalid", "untrusted"} {
		classes["resolution "+status] = &client.ResolutionError{Status: client.ResolutionErrorStatus(status)}
	}
	steps := []string{chatpresence.StepResolve, chatpresence.StepSourceProof, chatpresence.StepAnnounce, chatpresence.StepInboxOpen, chatpresence.StepChatInboxOpen}
	i := 0
	for name, cause := range classes {
		step := steps[i%len(steps)]
		i++
		t.Run(name, func(t *testing.T) {
			err := chatpresence.At(step, cause)
			if chatpresence.Final(context.Background(), err) {
				t.Fatal("a non-verdict error is final", err)
			}
			status := &messagesInboxStatus{admission: newAgentToolAdmission()}
			attempts := 0
			readmitted := make(chan struct{})
			served := make(chan struct{})
			ctx, cancel := context.WithCancel(testCaller(t))
			defer cancel()
			ended := serveAgentConnection(ctx, func(ctx context.Context) {
				superviseAgentPresence(ctx, func(ctx context.Context, ready func(string), _ bool, _ func()) error {
					attempts++
					if attempts <= 3 {
						return err
					}
					ready("readmitted")
					status.admission.Confirm(time.Now().Add(time.Minute))
					close(readmitted)
					<-ctx.Done()
					return ctx.Err()
				}, status, readmitImmediately, time.Now)
			}, &agentMCPFixtureBackend{}, func(ctx context.Context, _ gateway.Backend) error {
				select {
				case <-readmitted:
				case <-ctx.Done():
					return ctx.Err()
				}
				close(served)
				return nil
			})
			select {
			case <-served:
			default:
				t.Fatal("the helper ended on a loss", ended)
			}
			if status.admission.Snapshot().Final || attempts != 4 {
				t.Fatal("loss was not admitted again", status.admission.Snapshot().Final, attempts)
			}
		})
	}
}

// Each enrollment verdict parks the helper (ruling 2026-11-26, 1): the
// connection keeps serving, presence is not retried, and every tool answers
// refused naming the verdict, the step and the next step.
func TestAgentPresenceVerdictParksTheHelper(t *testing.T) {
	for _, tc := range []struct {
		err  error
		word string
	}{
		{chatpresence.At(chatpresence.StepChatInboxOpen, &chatpresence.InboxOutcomeError{Outcome: messages.OutcomeForbidden}), "inbox_forbidden at chat_inbox_open"},
		{chatpresence.At(chatpresence.StepInboxOpen, &chatpresence.InboxOutcomeError{Outcome: messages.OutcomeEnded}), "inbox_ended at inbox_open"},
		{chatpresence.At(chatpresence.StepAnnounce, &chatpresence.AnnounceOutcomeError{Outcome: wire.ApplicationOutcomeForbidden, Renewal: true}), "announce_forbidden at announce"},
		{chatpresence.At(chatpresence.StepChatInboxOpen, &chatpresence.TerminalError{Cause: chatpresence.ErrContextChanged}), "context_changed at chat_inbox_open"},
	} {
		t.Run(tc.word, func(t *testing.T) {
			status := &messagesInboxStatus{admission: newAgentToolAdmission()}
			var mu sync.Mutex
			attempts := 0
			returned := make(chan struct{})
			ctx, cancel := context.WithCancel(testCaller(t))
			defer cancel()
			err := serveAgentConnection(ctx, func(ctx context.Context) {
				superviseAgentPresence(ctx, func(context.Context, func(string), bool, func()) error {
					mu.Lock()
					defer mu.Unlock()
					attempts++
					return tc.err
				}, status, readmitImmediately, time.Now)
				close(returned)
			}, &agentMCPFixtureBackend{}, func(ctx context.Context, _ gateway.Backend) error {
				// The server still serves after the verdict, and the parked
				// supervisor holds until the host closes the connection.
				tick := time.NewTicker(5 * time.Millisecond)
				defer tick.Stop()
				for {
					final := status.admission.Snapshot().Final
					if final {
						break
					}
					select {
					case <-tick.C:
					case <-ctx.Done():
						return ctx.Err()
					}
				}
				select {
				case <-returned:
					t.Error("the parked supervisor ended before the host closed the connection")
				default:
				}
				return nil
			})
			if err != nil {
				t.Fatal("the verdict ended the connection", err)
			}
			state, detail := status.admission.Unavailable()
			if state != chatpresence.Refused || !strings.Contains(detail, "("+tc.word+")") || !strings.Contains(detail, "start a new chat") {
				t.Fatal("tools were not refused with the verdict", state, detail)
			}
			mu.Lock()
			defer mu.Unlock()
			if attempts > 2 {
				t.Fatal("a verdict was retried", attempts)
			}
		})
	}
}

// An invalid answer is retried slowly, as version skew is, and tools name
// invalid input (ruling 2026-11-26, 2).
func TestAgentPresenceInvalidIsRetriedSlowly(t *testing.T) {
	for _, invalid := range []error{
		chatpresence.At(chatpresence.StepInboxOpen, &chatpresence.InboxOutcomeError{Outcome: messages.OutcomeInvalid}),
		chatpresence.At(chatpresence.StepAnnounce, &chatpresence.AnnounceOutcomeError{Outcome: wire.ApplicationOutcomeInvalid}),
	} {
		ctx, cancel := context.WithCancel(testCaller(t))
		status := &messagesInboxStatus{admission: newAgentToolAdmission()}
		waits, after := supervisedWaits(cancel, 2)
		superviseAgentPresence(ctx, func(context.Context, func(string), bool, func()) error { return invalid }, status, after, time.Now)
		if want := []time.Duration{agentPresenceRefusedRetry, agentPresenceRefusedRetry}; len(*waits) != 2 || (*waits)[0] != want[0] || (*waits)[1] != want[1] {
			t.Fatal(invalid, *waits)
		}
		if state, detail := status.admission.Unavailable(); state != chatpresence.Refused || status.admission.Snapshot().Final || !strings.Contains(detail, "invalid input") {
			t.Fatal(invalid, state, detail)
		}
	}
}

// deadlineDirectory records each Announce's deadline.
type deadlineDirectory struct {
	mu        sync.Mutex
	deadlines []time.Time
}

func (d *deadlineDirectory) Announce(ctx context.Context, p wire.ApplicationPresence) (wire.ApplicationChange, error) {
	deadline, _ := ctx.Deadline()
	d.mu.Lock()
	defer d.mu.Unlock()
	d.deadlines = append(d.deadlines, deadline)
	return wire.ApplicationChange{Outcome: wire.ApplicationOutcomeApplied, Instance: "instance"}, nil
}

func (d *deadlineDirectory) Withdraw(context.Context, string, string) (wire.ApplicationChange, error) {
	return wire.ApplicationChange{Outcome: wire.ApplicationOutcomeApplied}, nil
}

// Each presence call runs until the end of the lease it protects: the new
// lease for the first admission, the current confirmed lease for a renewal.
// No fixed per-call budget cuts it shorter.
func TestAgentPresenceCallsRunUntilTheLeaseEnd(t *testing.T) {
	directory := new(deadlineDirectory)
	status := &messagesInboxStatus{admission: newAgentToolAdmission()}
	var opens []time.Time
	var leases []time.Time
	ticks := make(chan time.Time, 1)
	// The fixture answers at once. A caller deadline earlier than the lease
	// end would cap the call's deadline, so this caller carries none.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	started := time.Now()
	err := maintainAgentPresenceWithPolicy(ctx, directory, func(ctx context.Context, _, _ string) error {
		deadline, _ := ctx.Deadline()
		opens = append(opens, deadline)
		leases = append(leases, status.admission.Snapshot().Deadline)
		if len(opens) == 1 {
			ticks <- time.Time{}
		} else {
			cancel()
		}
		return nil
	}, "fixture-agent", "native-child", nil, ticks, agentPresencePolicy{Admission: status.admission})
	if !errors.Is(err, context.Canceled) || len(opens) != 2 || len(directory.deadlines) != 2 {
		t.Fatal(err, opens, directory.deadlines)
	}
	first := directory.deadlines[0]
	if first.Before(started.Add(agentPresenceLease)) || first.After(time.Now().Add(agentPresenceLease)) || !opens[0].Equal(first) {
		t.Fatal(fmt.Sprintf("first admission deadline %v, open %v, want the new lease end", first, opens[0]))
	}
	if !directory.deadlines[1].Equal(leases[1]) || !opens[1].Equal(leases[1]) || leases[1].IsZero() {
		t.Fatal(fmt.Sprintf("renewal deadlines %v and %v, want the confirmed lease end %v", directory.deadlines[1], opens[1], leases[1]))
	}
}
