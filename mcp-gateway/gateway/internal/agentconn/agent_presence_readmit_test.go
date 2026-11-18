package agentconn

import (
	"context"
	"errors"
	"fmt"
	chatpresence "github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/presence"
	"reflect"
	"strings"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-identity/listen"
)

func readmitImmediately(time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	ch <- time.Time{}
	return ch
}

// A source proof that fails with a transport, decode, service or resolution
// error is a loss of the canonical presence, never a verdict: neither the
// source nor the canonical admission is refused, no dependent presence is
// announced, and the canonical connection keeps admitting again.
func TestChatSourceErrorClassesAreLosses(t *testing.T) {
	for _, cause := range []error{&messages.Refusal{Word: "bad_string"}, messages.DispatchError("mismatched_response"), &client.ResolutionError{Status: client.ResolutionErrorStatus("forbidden")}, listen.ErrServerUntrusted} {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		a := newAgentToolAdmission()
		a.Confirm(time.Now().Add(time.Minute))
		p := &statusMessagesProbe{err: cause}
		b := &messagesBackend{instance: "original-source", contextName: "original-context", status: &messagesInboxStatus{admission: a, chatSource: true}, native: func(context.Context) (nativeMessages, error) { return p, nil }}
		status := &messagesInboxStatus{admission: newAgentToolAdmission(), chatReceiver: true, chatSource: true, chatID: codexAttachThread, chatSourceProof: b.chatSourceProof, chatSourceClient: b.chatSourceClient}
		directory := new(agentPresenceFixture)
		waits, after := supervisedWaits(cancel, 4)
		superviseAgentPresence(ctx, func(ctx context.Context, ready func(string), readmit bool, _ func()) error {
			return agentPresenceAttempt(ctx, directory, func(context.Context) nativeMessages { return p }, "oa-codex-integration", fixtureNativeChatContext(codexAttachThread), ready, status, readmit)
		}, status, after, time.Now)
		if status.admission.Snapshot().Final || a.Snapshot().Final || a.Snapshot().Refused != nil || len(directory.announcements) != 0 || len(*waits) != 4 {
			t.Fatal("source error class ended the chat", cause, status.admission.Snapshot().Final, a.Snapshot().Final, a.Snapshot().Refused, len(directory.announcements), *waits)
		}
		lost := status.admission.Snapshot().Cause
		if chatpresence.Step(lost) != chatpresence.StepSourceProof || chatpresence.Final(context.Background(), lost) {
			t.Fatal("loss step", cause, lost)
		}
	}
}

func TestChatSourceEstablishedUnknownFieldWaitsForOriginalProof(t *testing.T) {
	a := newAgentToolAdmission()
	cause := &messages.Refusal{Word: "unknown_field"}
	a.Confirm(time.Now().Add(time.Minute))
	a.Refuse(cause, false)
	p := new(statusMessagesProbe)
	b := &messagesBackend{instance: "original-source", contextName: "original-context", status: &messagesInboxStatus{admission: a, chatSource: true}, native: func(context.Context) (nativeMessages, error) { return p, nil }}
	_, finish, _, err := b.chatSourceProof(t.Context())
	finish()
	if !chatpresence.VersionSkew(err) || chatpresence.Final(t.Context(), err) || len(p.snapshot()) != 0 {
		t.Fatal("known skew dispatched or became permanently final", err, p.snapshot())
	}
	a.Confirm(time.Now().Add(time.Minute))
	_, finish, outcome, err := b.chatSourceProof(t.Context())
	finish()
	if err != nil || outcome != messages.OutcomeOpened || len(p.snapshot()) != 1 {
		t.Fatal("same original source did not reprove", outcome, err, p.snapshot())
	}
}

// After a recoverable loss the same connection keeps its server and context:
// the old instance is left to lapse, tools answer unavailable, and a new instance
// opens the same context. Calls then use the new instance.
func TestAgentPresenceReadmitsSameContextUnderNewInstance(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	status := &messagesInboxStatus{admission: newAgentToolAdmission()}
	f := &agentPresenceFixture{announce: func(n int) (wire.ApplicationChange, error) {
		switch n {
		case 1:
			return wire.ApplicationChange{Outcome: wire.ApplicationOutcomeApplied, Instance: "first"}, nil
		case 2: // the runtime no longer knows the original lease
			return wire.ApplicationChange{Outcome: wire.ApplicationOutcomeStale}, nil
		default:
			return wire.ApplicationChange{Outcome: wire.ApplicationOutcomeApplied, Instance: "second"}, nil
		}
	}}
	var opened []string
	open := func(_ context.Context, instance, contextName string) error {
		opened = append(opened, instance+"/"+contextName)
		return nil
	}
	never := make(chan time.Time)
	attempts := 0
	var unavailableBetween bool
	superviseAgentPresence(ctx, func(ctx context.Context, ready func(string), readmit bool, stop func()) error {
		attempts++
		ticks := make(chan time.Time, 1)
		if attempts == 1 {
			ticks <- time.Time{}
		} else {
			_, _, admitted := status.admission.Begin(ctx)
			unavailableBetween = !admitted
		}
		return maintainAgentPresenceWithPolicy(ctx, f, open, "fixture-agent", "native-kept", func(instance string) {
			ready(instance)
			if instance == "second" {
				cancel()
			}
		}, ticks, agentPresencePolicy{Admission: status.admission, Readmit: readmit, Instance: status.setInstance, After: func(time.Duration) <-chan time.Time { return never }}, stop)
	}, status, readmitImmediately, time.Now)
	if attempts != 2 {
		t.Fatal(attempts)
	}
	if !unavailableBetween {
		t.Fatal("tools stayed available while no inbox was open")
	}
	if status.currentInstance() != "second" || !reflect.DeepEqual(opened, []string{"first/native-kept", "second/native-kept"}) {
		t.Fatal(status.currentInstance(), opened)
	}
	// The lost instance lapses at the runtime; withdrawing it would tell
	// senders the chat closed while this connection re-admits.
	if !reflect.DeepEqual(f.withdrawals, []string{"fixture-agent:second"}) {
		t.Fatal(f.withdrawals)
	}
	b := &messagesBackend{instance: "first", status: status}
	if b.inboxInstance() != "second" {
		t.Fatal("backend kept the withdrawn instance")
	}
}

// supervisedWaits records each wait the supervisor asks for and cancels after
// the given count, answering every wait at once.
func supervisedWaits(cancel context.CancelFunc, limit int) (*[]time.Duration, func(time.Duration) <-chan time.Time) {
	var waits []time.Duration
	return &waits, func(d time.Duration) <-chan time.Time {
		waits = append(waits, d)
		if len(waits) >= limit {
			cancel()
		}
		return readmitImmediately(d)
	}
}

// Another holder keeping the context for longer than one lease length is
// refused and retried slowly; it is never taken over and the connection stays.
func TestAgentPresenceHeldIsRefusedAndRetriedSlowly(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	status := &messagesInboxStatus{admission: newAgentToolAdmission()}
	clock := time.Now()
	attempts := 0
	held := &chatpresence.InboxOutcomeError{Outcome: messages.OutcomeHeld}
	waits, after := supervisedWaits(cancel, 4)
	superviseAgentPresence(ctx, func(_ context.Context, ready func(string), _ bool, _ func()) error {
		attempts++
		clock = clock.Add(20 * time.Second)
		if attempts == 1 {
			ready("first")
			status.admission.Confirm(clock.Add(time.Hour))
			return &chatpresence.LostError{Cause: errors.New("agent presence original confirmed lease expired")}
		}
		return &chatpresence.LostError{Cause: held}
	}, status, after, func() time.Time { return clock })
	// Held within one lease length backs off as usual; held for longer is
	// refused and waits the slow cadence.
	want := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, agentPresenceRefusedRetry}
	if !reflect.DeepEqual(*waits, want) || attempts != 4 {
		t.Fatal(*waits, attempts)
	}
	if _, _, ok := status.admission.Begin(context.Background()); ok {
		t.Fatal("held context left tools available")
	}
	if state, detail := status.admission.Unavailable(); state != chatpresence.Refused || detail == "" {
		t.Fatal(state, detail)
	}
}

// An enrollment refusal is final for the connection once a fresh attempt
// confirms it: presence is never retried and tools answer refused until the
// host closes stdio (architect review 10, B1). An announce refusal is
// confirmed the same way (ruling 2026-11-28, 2). A first admission that fails, for example while the runtime
// is down, is retried with backoff until it succeeds.
func TestAgentPresenceRefusalIsFinalAndInitialFailuresAreRetried(t *testing.T) {
	for _, refusal := range []error{
		&chatpresence.InboxOutcomeError{Outcome: messages.OutcomeForbidden},
		&chatpresence.InboxOutcomeError{Outcome: messages.OutcomeEnded},
		&chatpresence.TerminalError{Cause: chatpresence.ErrContextChanged},
		&chatpresence.AnnounceOutcomeError{Outcome: wire.ApplicationOutcomeForbidden},
	} {
		ctx, cancel := context.WithCancel(context.Background())
		status := &messagesInboxStatus{admission: newAgentToolAdmission()}
		attempts := 0
		var waits []time.Duration
		done := make(chan struct{})
		go func() {
			defer close(done)
			superviseAgentPresence(ctx, func(_ context.Context, ready func(string), _ bool, _ func()) error {
				attempts++
				if attempts == 1 {
					ready("first")
					return &chatpresence.LostError{Cause: errors.New("lost")}
				}
				return refusal
			}, status, func(d time.Duration) <-chan time.Time { waits = append(waits, d); return readmitImmediately(d) }, time.Now)
		}()
		deadline := time.Now().Add(5 * time.Second)
		for {
			if state, _ := status.admission.Unavailable(); state == chatpresence.Refused {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("refusal never recorded", refusal)
			}
			time.Sleep(5 * time.Millisecond)
		}
		time.Sleep(50 * time.Millisecond)
		cancel()
		<-done
		wantAttempts, want := 3, []time.Duration{time.Second, agentReadmitFirstDelay}
		var announce *chatpresence.AnnounceOutcomeError
		var inbox *chatpresence.InboxOutcomeError
		var terminal *chatpresence.TerminalError
		_ = announce
		if errors.As(refusal, &inbox) && inbox.Outcome == messages.OutcomeEnded || errors.As(refusal, &terminal) {
			wantAttempts, want = 2, []time.Duration{time.Second}
		}
		if attempts != wantAttempts || !reflect.DeepEqual(waits, want) {
			t.Fatal(refusal, attempts, waits)
		}
		status.admission.Confirm(time.Now().Add(time.Minute))
		if _, _, ok := status.admission.Begin(context.Background()); ok {
			t.Fatal("a final refusal was revived by a confirmation")
		}
	}
	initial := errors.New("runtime unavailable at start")
	ctx, cancel := context.WithCancel(context.Background())
	status := &messagesInboxStatus{admission: newAgentToolAdmission()}
	attempts := 0
	waits, after := supervisedWaits(cancel, 7)
	superviseAgentPresence(ctx, func(_ context.Context, ready func(string), _ bool, _ func()) error {
		attempts++
		return initial
	}, status, after, time.Now)
	if want := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 30 * time.Second, 30 * time.Second}; !reflect.DeepEqual(*waits, want) || attempts != 7 {
		t.Fatal(*waits, attempts)
	}
	if state, _ := status.admission.Unavailable(); state != chatpresence.Connecting {
		t.Fatal("never admitted connection state", state)
	}
}

// A runtime newer than this helper (its decoder refuses an unknown field, as
// the 10-30 copy refused Inbox.reach) is named as version skew, with the
// update to make, and retried slowly.
func TestAgentPresenceVersionSkewIsNamed(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	status := &messagesInboxStatus{admission: newAgentToolAdmission()}
	waits, after := supervisedWaits(cancel, 2)
	superviseAgentPresence(ctx, func(context.Context, func(string), bool, func()) error {
		return fmt.Errorf("agent presence renewal inbox open: %w", &messages.Refusal{Word: "unknown_field", Offset: 40})
	}, status, after, time.Now)
	if want := []time.Duration{agentPresenceRefusedRetry, agentPresenceRefusedRetry}; !reflect.DeepEqual(*waits, want) {
		t.Fatal(*waits)
	}
	if state, detail := status.admission.Unavailable(); state != chatpresence.Refused || !strings.Contains(detail, "Update the connection") {
		t.Fatal(state, detail)
	}
}

// A panic inside a presence attempt is recovered and retried.
func TestAgentPresencePanicIsRecovered(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	attempts := 0
	_, after := supervisedWaits(cancel, 2)
	superviseAgentPresence(ctx, func(context.Context, func(string), bool, func()) error {
		attempts++
		panic("synthetic presence fault")
	}, &messagesInboxStatus{admission: newAgentToolAdmission()}, after, time.Now)
	if attempts != 2 {
		t.Fatal(attempts)
	}
}

// F53, ruling 2026-11-28, 2: one Announce forbidden is a loss the next
// attempt, one second later, confirms or clears. Forbidden then admission
// does not park; forbidden, a transport loss, forbidden does not park; two
// in a row park.
func TestAgentPresenceAnnounceForbiddenIsConfirmedOnce(t *testing.T) {
	forbidden := &chatpresence.AnnounceOutcomeError{Outcome: wire.ApplicationOutcomeForbidden}
	renewal := &chatpresence.AnnounceOutcomeError{Outcome: wire.ApplicationOutcomeForbidden, Renewal: true}
	transport := errors.New("io: read/write on closed pipe")
	for name, c := range map[string]struct {
		sequence []error // nil admits, then the attempt returns a loss
		parked   bool
	}{
		"forbidden then admission":         {sequence: []error{forbidden, nil, transport}, parked: false},
		"renewal forbidden then admission": {sequence: []error{nil, renewal, nil, transport}, parked: false},
		"forbidden, transport, forbidden":  {sequence: []error{forbidden, transport, forbidden, transport}, parked: false},
		"two forbidden in a row":           {sequence: []error{forbidden, forbidden}, parked: true},
		"renewal forbidden then forbidden": {sequence: []error{nil, renewal, forbidden}, parked: true},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			status := &messagesInboxStatus{admission: newAgentToolAdmission()}
			attempts := 0
			done := make(chan struct{})
			go func() {
				defer close(done)
				superviseAgentPresence(ctx, func(_ context.Context, ready func(string), _ bool, _ func()) error {
					i := attempts
					attempts++
					if i >= len(c.sequence) {
						cancel()
						return transport
					}
					if c.sequence[i] == nil {
						ready(fmt.Sprintf("instance-%d", i))
						return &chatpresence.LostError{Cause: transport}
					}
					return c.sequence[i]
				}, status, readmitImmediately, time.Now)
			}()
			deadline := time.Now().Add(testBound(t))
			for {
				select {
				case <-done:
				default:
					if state, _ := status.admission.Unavailable(); !c.parked || state != chatpresence.Refused {
						if time.Now().After(deadline) {
							t.Fatal("supervisor neither parked nor ended", c.parked, state)
						}
						time.Sleep(5 * time.Millisecond)
						continue
					}
					// Parked: no attempt follows the confirmation.
					time.Sleep(50 * time.Millisecond)
					cancel()
					<-done
				}
				break
			}
			state, _ := status.admission.Unavailable()
			if c.parked {
				if state != chatpresence.Refused || attempts != len(c.sequence) {
					t.Fatal("not parked after a confirmed forbidden", state, attempts)
				}
				return
			}
			if attempts != len(c.sequence)+1 {
				t.Fatal("parked on an unconfirmed forbidden", state, attempts)
			}
		})
	}
}
