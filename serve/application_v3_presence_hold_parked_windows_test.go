package main

import (
	"context"
	"errors"
	"io"
	"sync/atomic"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-identity/listen"
	watch "github.com/openabstractions/abstraction-watch/go"
)

// The generated sender provides the complete Hold envelope. This fixture
// permits it to use only an undated parked exchange on the verified session.
type nativeParkedHoldTransport struct {
	ctx     context.Context
	session *listen.FrameSession
	frames  atomic.Int32
}

func (*nativeParkedHoldTransport) ExchangeFrame([]byte) ([]byte, error) {
	return nil, errors.New("Hold selected the ordinary native sender")
}

func (x *nativeParkedHoldTransport) ExchangeFrameParked(frame []byte, _ func(int64) ([]byte, error), encode func(*int64) ([]byte, error)) ([]byte, bool, error) {
	return x.session.ExchangeFrameParkedContext(x.ctx, frame, func(int64) ([]byte, error) {
		return nil, errors.New("Hold selected a timed native session")
	}, func(budget *int64) ([]byte, error) {
		if budget != nil || encode == nil {
			return nil, errors.New("Hold did not supply an undated parked encoder")
		}
		body, err := encode(budget)
		if err == nil {
			x.frames.Add(1)
		}
		return body, err
	})
}

func TestApplicationV3PresenceHoldNativeParkedPastSessionAge(t *testing.T) {
	for _, ending := range []struct {
		name    string
		outcome wire.ApplicationOutcome
	}{
		{name: "Rights revocation", outcome: wire.ApplicationOutcomeForbidden},
		{name: "client cancellation", outcome: wire.ApplicationOutcomeStale},
	} {
		t.Run(ending.name, func(t *testing.T) {
			f := newApplicationV3GatewayFixtureWithListener(t, func(endpoint string, directory *applicationDirectory, owner string, report func(error)) (*applicationsHost, error) {
				native, err := listen.ListenFramed(endpoint, listen.Program)
				if err != nil {
					return nil, err
				}
				life, stop := context.WithCancel(context.Background())
				listener := listen.SessionsWithParkedWait(native, listen.SessionOptions{
					Capabilities: listen.CapabilityTimeout,
					MaxAge:       watch.MaxWait,
				})
				return &applicationsHost{listener: listener, directory: directory, owner: owner, report: report,
					ctx: life, cancel: stop, slots: listen.NewCallAdmission(listen.DefaultMaxSessions)}, nil
			})
			bound, stop := testWaitContext(t, t.Context())
			defer stop()
			// The outer test watchdog stays separate from the undated Hold.
			call, cancel := context.WithCancel(t.Context())
			defer cancel()
			session, err := f.keep(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer session.Close()
			server, err := session.RetainParkedServerProcess()
			if err != nil {
				t.Fatalf("test hello did not establish the parked native server: %v", err)
			}
			server.Close()
			d := f.g.directory
			readLease := func() (applicationLease, bool) {
				d.mu.RLock()
				defer d.mu.RUnlock()
				lease, exists := d.instances[f.instance]
				return lease, exists
			}
			initial, exists := readLease()
			if !exists || initial.announcer == nil || initial.hold != nil {
				t.Fatal("existing native Announce did not establish an unheld instance")
			}
			transport := &nativeParkedHoldTransport{ctx: call, session: session}
			client := applications.NewApplicationsClient(transport)
			type result struct {
				change wire.ApplicationChange
				err    error
			}
			answered := make(chan result, 1)
			go func() {
				change, err := client.Hold("fixture", f.instance, watch.MaxWait.Milliseconds())
				answered <- result{change: change, err: err}
			}()
			var held *applicationPresenceHold
			for held == nil {
				lease, _ := readLease()
				held = lease.hold
				if held != nil {
					break
				}
				select {
				case <-d.presenceDeadlineChanged:
				case got := <-answered:
					t.Fatalf("Hold answered before custody: %+v %v", got.change, got.err)
				case <-bound.Done():
					t.Fatal(bound.Err())
				}
			}
			if ending.outcome == wire.ApplicationOutcomeForbidden {
				// Cross the plain Hold wait, the normal Applications receive
				// budget, and the shorter binding age. A regression can fail
				// immediately as soon as its old timer answers the request.
				// pastOldBudget carries the watch past both old budgets.
				const pastOldBudget = 2 * time.Second
				afterOldBudget := time.NewTimer(max(watch.MaxWait, applicationsCallBudget) + pastOldBudget)
				defer afterOldBudget.Stop()
				select {
				case <-afterOldBudget.C:
				case got := <-answered:
					t.Fatalf("Hold answered before the old budget elapsed: %+v %v", got.change, got.err)
				case <-bound.Done():
					t.Fatal(bound.Err())
				}
				d.mu.Lock()
				d.expireLocked()
				d.mu.Unlock()
				current, exists := readLease()
				if !exists || current.hold != held || current.value.Instance != f.instance || current.announcer == nil ||
					!sameInboxProcess(*current.announcer, *initial.announcer) || !current.deadline.Equal(initial.deadline) || !time.Now().After(initial.deadline) {
					t.Fatalf("parked Hold lost or renewed the original instance: current=%+v", current)
				}
				if err := f.g.policy.policy.Revoke(f.subject, ActionApplicationAnnounce, "app:fixture"); err != nil {
					t.Fatal(err)
				}
			} else {
				cancel()
			}
			select {
			case <-held.done:
				if held.result.Outcome != ending.outcome || held.result.Instance != "" {
					t.Fatalf("held owner ended with %+v, want %s", held.result, ending.outcome)
				}
			case <-bound.Done():
				t.Fatal(bound.Err())
			}
			select {
			case got := <-answered:
				if ending.outcome == wire.ApplicationOutcomeForbidden {
					if got.err != nil || got.change.Outcome != ending.outcome || got.change.Instance != "" {
						t.Fatalf("aged native Hold did not receive committed Rights refusal: %+v %v", got.change, got.err)
					}
				} else if !errors.Is(got.err, context.Canceled) && !errors.Is(got.err, io.EOF) && !listen.CallerClosed(got.err) {
					t.Fatalf("cancel did not end the native read: %+v %v", got.change, got.err)
				}
			case <-bound.Done():
				t.Fatal(bound.Err())
			}
			d.mu.RLock()
			_, present := d.instances[f.instance]
			end := d.presenceEnds["fixture\x00view"]
			d.mu.RUnlock()
			if present || end.Kind != applicationPresenceLapsed || transport.frames.Load() != 1 {
				t.Fatalf("Hold did not end once without renewal: present=%t end=%+v frames=%d", present, end, transport.frames.Load())
			}
		})
	}
}
