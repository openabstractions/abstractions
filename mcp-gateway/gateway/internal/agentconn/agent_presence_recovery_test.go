package agentconn

import (
	"context"
	"errors"
	chatpresence "github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/presence"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// A renewal failure ends the attempt as a loss that names its step: an
// Announce error, an inbox open answering unavailable or unknown, a refusal
// and a lease that ran out before the answer. None is retried within the
// lease and none leaves tools admitted. Only an unreconciled explicit Open
// waits within the lease; the same instance then renews.
func TestAgentPresenceTransientRecoveryIsSuspendedAndBounded(t *testing.T) {
	for _, mode := range []string{"announce-error", "inbox-unavailable", "inbox-unknown", "revoked", "late-positive", "status-unknown", "parent-cancel"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			base := time.Now()
			now := base
			a := newAgentToolAdmission()
			ticks := make(chan time.Time, 1)
			never := make(chan time.Time)
			retry := make(chan time.Time, 1)
			retry <- base
			confirmed, opens, retries := 0, 0, 0
			f := &agentPresenceFixture{announce: func(n int) (wire.ApplicationChange, error) {
				if n == 2 {
					now = base.Add(10 * time.Second)
					switch mode {
					case "late-positive":
						now = base.Add(agentPresenceLease)
					case "parent-cancel":
						cancel()
						return wire.ApplicationChange{}, context.DeadlineExceeded
					case "announce-error":
						return wire.ApplicationChange{}, context.DeadlineExceeded
					}
				}
				if n == 3 {
					if _, _, ok := a.Begin(ctx); ok {
						t.Fatal("waiting renewal admitted tool effects")
					}
				}
				return wire.ApplicationChange{Outcome: wire.ApplicationOutcomeApplied, Instance: "original"}, nil
			}}
			policy := agentPresencePolicy{Admission: a, Now: func() time.Time { return now }, After: func(wait time.Duration) <-chan time.Time {
				if wait == agentPresenceRetryDelay {
					retries++
					return retry
				}
				confirmed++
				if confirmed == 2 {
					_, done, ok := a.Begin(ctx)
					if !ok {
						t.Fatal("positive original binding did not resume")
					}
					done()
					cancel()
				}
				return never
			}}
			err := maintainAgentPresenceWithPolicy(ctx, f, func(context.Context, string, string) error {
				opens++
				if opens != 2 {
					return nil
				}
				switch mode {
				case "inbox-unavailable":
					return &chatpresence.InboxOutcomeError{Outcome: messages.OutcomeUnavailable}
				case "inbox-unknown":
					return &chatpresence.InboxOutcomeError{Outcome: messages.OutcomeUnknown}
				case "revoked":
					return &chatpresence.InboxOutcomeError{Outcome: messages.OutcomeForbidden}
				case "status-unknown":
					return errMessagesInboxStatusUnknown
				}
				return nil
			}, "fixture-agent", "same-context", func(string) { ticks <- base }, ticks, policy)
			if err == nil || len(f.withdrawals) != 1 {
				t.Fatal(err, f.withdrawals)
			}
			for _, p := range f.announcements[1:] {
				if p.Instance != "original" || p.Contexts[0].Name != "same-context" {
					t.Fatal("replaced original association", p)
				}
			}
			if _, _, ok := a.Begin(t.Context()); ok {
				t.Fatal("tools stayed admitted after the attempt ended")
			}
			step := map[string]string{"announce-error": chatpresence.StepAnnounce, "inbox-unavailable": chatpresence.StepInboxOpen, "inbox-unknown": chatpresence.StepInboxOpen, "revoked": chatpresence.StepInboxOpen, "late-positive": chatpresence.StepLeaseExpired}[mode]
			switch mode {
			case "status-unknown":
				if !errors.Is(err, context.Canceled) || confirmed != 2 || retries != 1 {
					t.Fatal(err, confirmed, retries)
				}
			case "parent-cancel":
				if !errors.Is(err, context.Canceled) || retries != 0 {
					t.Fatal(err, retries)
				}
			default:
				if chatpresence.Step(err) != step || confirmed != 1 || retries != 0 {
					t.Fatal(err, chatpresence.Step(err), confirmed, retries)
				}
				if final := chatpresence.Final(context.Background(), err); final != (mode == "revoked") {
					t.Fatal("verdict classification", mode, err, final)
				}
			}
		})
	}
}

func TestAgentPresenceInitialUnknownNeverAdmitsOrRetries(t *testing.T) {
	a := newAgentToolAdmission()
	ready, timers := 0, 0
	f := &agentPresenceFixture{announce: func(int) (wire.ApplicationChange, error) {
		return wire.ApplicationChange{Outcome: wire.ApplicationOutcomeApplied, Instance: "original"}, nil
	}}
	err := maintainAgentPresenceWithPolicy(context.Background(), f, func(context.Context, string, string) error {
		return &chatpresence.InboxOutcomeError{Outcome: messages.OutcomeUnknown}
	}, "fixture-agent", "original-context", func(string) { ready++ }, nil, agentPresencePolicy{Admission: a, After: func(time.Duration) <-chan time.Time { timers++; return nil }})
	if err == nil || chatpresence.Step(err) != chatpresence.StepInboxOpen || ready != 0 || timers != 0 || len(f.withdrawals) != 1 {
		t.Fatal(err, ready, timers, f.withdrawals)
	}
	if _, _, ok := a.Begin(context.Background()); ok {
		t.Fatal("initial unknown admitted effects")
	}
}
