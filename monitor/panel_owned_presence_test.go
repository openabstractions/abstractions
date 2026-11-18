package main

import (
	"context"
	"errors"
	"io"
	"net"
	"reflect"
	"strings"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go-core/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-identity/listen"
)

func TestPanelOwnedPresenceUsesServiceHandle(t *testing.T) {
	calls := 0
	withdraws := 0
	p, err := announcePanelOwned(context.Background(), panelOwnedPresenceCalls{
		announce: func(_ context.Context, key string, in wire.ApplicationPresence) (wire.ApplicationChange, error) {
			calls++
			if !strings.HasPrefix(key, "a3.") || in.Instance != "" || in.Application != panelOwnedApplication || len(in.Interfaces) != 0 {
				t.Fatalf("initial presence %#v", in)
			}
			return wire.ApplicationChange{Outcome: wire.ApplicationOutcomeApplied, Instance: "service-issued"}, nil
		},
		withdraw: func(_ context.Context, app, instance string) error {
			withdraws++
			if app != panelOwnedApplication || instance != "service-issued" {
				t.Fatalf("withdraw %s %s", app, instance)
			}
			return nil
		},
	})
	if err != nil || p.instance != "service-issued" || calls != 1 {
		t.Fatalf("announcement %#v %v", p, err)
	}
	p.withdraw()
	p.withdraw()
	if withdraws != 1 {
		t.Fatalf("withdraws %d", withdraws)
	}
}

func TestPanelOwnedHeartbeatNeverRebinds(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change wire.ApplicationChange
		err    error
		want   bool
	}{
		{"current", wire.ApplicationChange{Outcome: wire.ApplicationOutcomeApplied, Instance: "service-issued"}, nil, true},
		{"different handle", wire.ApplicationChange{Outcome: wire.ApplicationOutcomeApplied, Instance: "replacement"}, nil, false},
		{"expired", wire.ApplicationChange{Outcome: wire.ApplicationOutcomeStale}, nil, false},
		{"unavailable", wire.ApplicationChange{}, errors.New("unavailable"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			keys := map[string]bool{}
			p := &panelOwnedPresence{instance: "service-issued", calls: panelOwnedPresenceCalls{announce: func(_ context.Context, key string, in wire.ApplicationPresence) (wire.ApplicationChange, error) {
				if !strings.HasPrefix(key, "a3.") || keys[key] || in.Instance != "service-issued" || len(in.Interfaces) != 0 {
					t.Fatalf("heartbeat %#v key%s", in, key)
				}
				keys[key] = true
				return tc.change, tc.err
			}}}
			for n := 0; n < 2; n++ {
				if got := p.renew(context.Background(), p.calls); got != tc.want {
					t.Fatalf("renew%v want%v", got, tc.want)
				}
			}
			if p.instance != "service-issued" {
				t.Fatal("heartbeat rebound the Core")
			}
		})
	}
}

func TestPanelOwnedHoldFallsBackOnlyOnRuledAnswers(t *testing.T) {
	const instance = "service-issued"
	for _, tc := range []struct {
		name         string
		change       wire.ApplicationChange
		err          error
		priorApplied bool
		cancelHold   bool
		wantRenew    bool
	}{
		{name: "older_runtime", err: &applications.ServiceError{Code: applications.ServiceErrorCodeUnknownMethod}, wantRenew: true},
		{name: "hold_limit_after_applied", change: wire.ApplicationChange{Outcome: wire.ApplicationOutcomeUnavailable, Reason: "hold_limit"}, priorApplied: true, wantRenew: true},
		{name: "transport", err: errors.New("unknown_method")},
		{name: "forbidden", change: wire.ApplicationChange{Outcome: wire.ApplicationOutcomeForbidden}},
		{name: "unavailable", change: wire.ApplicationChange{Outcome: wire.ApplicationOutcomeUnavailable, Reason: "process"}},
		{name: "unexpected_instance", change: wire.ApplicationChange{Outcome: wire.ApplicationOutcomeUnavailable, Reason: "hold_limit", Instance: "replacement"}},
		{name: "shutdown", err: context.Canceled, cancelHold: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			initialEnd := time.Now().Add(panelOwnedRenewal)
			var confirmed time.Time
			wantRenewalDeadline := initialEnd
			if tc.priorApplied {
				confirmed = initialEnd.Add(panelOwnedRenewal - panelOwnedLease)
				wantRenewalDeadline = confirmed.Add(panelOwnedLease)
			}
			var holds, renewals, retires int
			p := &panelOwnedPresence{instance: instance, calls: panelOwnedPresenceCalls{
				hold: func(_ context.Context, presence wire.ApplicationPresence) (time.Time, wire.ApplicationChange, error) {
					holds++
					if presence.Application != panelOwnedApplication || presence.Instance != instance {
						t.Fatalf("Hold changed ownership: %+v", presence)
					}
					if tc.cancelHold {
						cancel()
					}
					return confirmed, tc.change, tc.err
				},
				announce: func(call context.Context, key string, presence wire.ApplicationPresence) (wire.ApplicationChange, error) {
					renewals++
					if !strings.HasPrefix(key, "a3.") || presence.Instance != instance || presence.LeaseMs != panelOwnedLease.Milliseconds() {
						t.Fatalf("fallback changed ownership: %+v %q", presence, key)
					}
					if deadline, ok := call.Deadline(); !ok || !deadline.Equal(wantRenewalDeadline) {
						t.Fatalf("fallback deadline %v, want %v", deadline, wantRenewalDeadline)
					}
					cancel()
					return wire.ApplicationChange{Outcome: wire.ApplicationOutcomeApplied, Instance: instance}, nil
				},
			}}
			p.leaseEnd.Store(initialEnd.UnixNano())
			p.heartbeat(ctx, func(context.Context) bool {
				t.Fatal("fallback or refusal attempted readmission")
				return false
			}, func() { retires++ })
			if holds != 1 || renewals > 1 || retires > 1 || (renewals == 1) != tc.wantRenew || (retires == 1) != (!tc.wantRenew && !tc.cancelHold) {
				t.Fatalf("unexpected calls: holds %d, renewals %d, retires %d", holds, renewals, retires)
			}
			if p.instance != instance {
				t.Fatal("Hold or fallback rebound the Core")
			}
		})
	}
}

func TestPanelOwnedHoldReadmitsOnlyItsOriginalInstance(t *testing.T) {
	const instance = "service-issued"
	applied := wire.ApplicationChange{Outcome: wire.ApplicationOutcomeApplied, Instance: instance}
	stale := wire.ApplicationChange{Outcome: wire.ApplicationOutcomeStale}
	forbidden := wire.ApplicationChange{Outcome: wire.ApplicationOutcomeForbidden, Reason: "rights"}
	for _, tc := range []struct {
		name       string
		first      wire.ApplicationChange
		holdErr    error
		readmitted wire.ApplicationChange
		want       []string
	}{
		{name: "session close", holdErr: net.ErrClosed, readmitted: applied, want: []string{"initial", "hold", "resolve", "announce", "reopen"}},
		{name: "stale hold", first: stale, readmitted: applied, want: []string{"initial", "hold", "resolve", "announce", "reopen"}},
		{name: "instance gone", holdErr: io.EOF, readmitted: stale, want: []string{"initial", "hold", "resolve", "announce", "retire"}},
		{name: "replacement refused", holdErr: io.EOF, readmitted: wire.ApplicationChange{Outcome: wire.ApplicationOutcomeApplied, Instance: "replacement"}, want: []string{"initial", "hold", "resolve", "announce", "retire"}},
		{name: "announce rights refused", holdErr: io.EOF, readmitted: forbidden, want: []string{"initial", "hold", "resolve", "announce", "retire"}},
		{name: "hold rights refused", first: forbidden, want: []string{"initial", "hold", "retire"}},
		{name: "proof refusal with closing error", holdErr: errors.Join(listen.ErrCallerProofUnmet, net.ErrClosed), want: []string{"initial", "hold", "retire"}},
		{name: "untrusted server with EOF", holdErr: errors.Join(listen.ErrServerUntrusted, io.EOF), want: []string{"initial", "hold", "retire"}},
		{name: "local deadline", holdErr: errors.Join(context.DeadlineExceeded, net.ErrClosed), want: []string{"initial", "hold", "retire"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var calls []string
			var firstKey string
			checkInstance := func(presence wire.ApplicationPresence) {
				t.Helper()
				if presence.Application != panelOwnedApplication || presence.Instance != instance || presence.LeaseMs != panelOwnedLease.Milliseconds() || len(presence.Interfaces) != 0 || len(presence.Contexts) != 0 {
					t.Fatalf("changed the Core's exact presence: %+v", presence)
				}
			}
			p, err := announcePanelOwned(ctx, panelOwnedPresenceCalls{
				announce: func(_ context.Context, key string, presence wire.ApplicationPresence) (wire.ApplicationChange, error) {
					calls = append(calls, "initial")
					firstKey = key
					if !strings.HasPrefix(key, "a3.") || presence.Instance != "" {
						t.Fatalf("bad initial Announce: %+v %q", presence, key)
					}
					return applied, nil
				},
				hold: func(_ context.Context, presence wire.ApplicationPresence) (time.Time, wire.ApplicationChange, error) {
					calls = append(calls, "hold")
					checkInstance(presence)
					return time.Time{}, tc.first, tc.holdErr
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			resolve := func(admit context.Context) (panelOwnedPresenceCalls, error) {
				calls = append(calls, "resolve")
				if admit != ctx {
					t.Fatal("readmission escaped the holder context")
				}
				return panelOwnedPresenceCalls{
					announce: func(call context.Context, key string, presence wire.ApplicationPresence) (wire.ApplicationChange, error) {
						calls = append(calls, "announce")
						checkInstance(presence)
						if call != admit || !strings.HasPrefix(key, "a3.") || key == firstKey {
							t.Fatalf("readmission reused its initial request: %q", key)
						}
						return tc.readmitted, nil
					},
					hold: func(call context.Context, presence wire.ApplicationPresence) (time.Time, wire.ApplicationChange, error) {
						calls = append(calls, "reopen")
						checkInstance(presence)
						if call != ctx {
							t.Fatal("new Hold escaped the holder context")
						}
						cancel()
						return time.Time{}, wire.ApplicationChange{}, call.Err()
					},
				}, nil
			}
			p.heartbeat(ctx, func(call context.Context) bool { return p.readmit(call, resolve) }, func() { calls = append(calls, "retire") })
			if !reflect.DeepEqual(calls, tc.want) || p.instance != instance {
				t.Fatalf("calls %v, want %v. Core instance %q", calls, tc.want, p.instance)
			}
		})
	}
}

func TestPanelOwnedPresenceUncertaintyNeverMintsReplacement(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change wire.ApplicationChange
		err    error
	}{
		{"lost reply", wire.ApplicationChange{}, errors.New("lost reply")},
		{"refused", wire.ApplicationChange{Outcome: wire.ApplicationOutcomeForbidden, Reason: "policy"}, nil},
		{"missing handle", wire.ApplicationChange{Outcome: wire.ApplicationOutcomeApplied}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			p, err := announcePanelOwned(context.Background(), panelOwnedPresenceCalls{announce: func(context.Context, string, wire.ApplicationPresence) (wire.ApplicationChange, error) {
				calls++
				return tc.change, tc.err
			}})
			if p != nil || err == nil || calls != 1 {
				t.Fatalf("uncertain result %#v %v calls%d", p, err, calls)
			}
		})
	}
}

// A renewal runs until the end of the lease it renews, and each applied
// renewal moves that end.
func TestPanelOwnedRenewalDeadlineIsTheLeaseEnd(t *testing.T) {
	var deadlines []time.Time
	p, err := announcePanelOwned(t.Context(), panelOwnedPresenceCalls{announce: func(ctx context.Context, _ string, in wire.ApplicationPresence) (wire.ApplicationChange, error) {
		deadline, _ := ctx.Deadline()
		deadlines = append(deadlines, deadline)
		return wire.ApplicationChange{Outcome: wire.ApplicationOutcomeApplied, Instance: "service-issued"}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	first := p.lease()
	call, cancel := context.WithDeadline(t.Context(), p.lease())
	ok := p.renew(call, p.calls)
	cancel()
	if !ok || !deadlines[1].Equal(first) || p.lease().Before(first) || p.lease().After(time.Now().Add(panelOwnedLease)) {
		t.Fatal(ok, deadlines, first, p.lease())
	}
}
