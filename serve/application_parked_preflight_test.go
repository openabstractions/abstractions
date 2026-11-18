package main

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go-core/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/go/privatedir/privatetest"
	"github.com/openabstractions/abstraction-identity/listen"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

func TestApplicationsParkedPreflightRequiresTypedWaitAndAdmission(t *testing.T) {
	const v2 = "abstraction.facade/applications@2"
	const v3 = "abstraction.facade/applications@3"
	const messages = "abstraction.facade/messages@1"
	const legacyArgs = `{"cursor":"","wait_ms":30000}`
	const headers = `{"instance":"","context":"fixture","view":"headers","after":"","revision":"","wait_ms":30000}`
	const body = `{"instance":"fixture","context":"fixture","view":"body","after":"","revision":"","wait_ms":30000}`
	full := &applicationsHost{v3: &applicationV3Gateway{}, messages: &messageStore{}}
	for _, test := range []struct {
		name, contract, method, args, suffix string
		host                                 *applicationsHost
		want                                 error
	}{
		{"ordinary", v2, "Observe", legacyArgs, "", full, nil},
		{"legacy observation", v2, "Observe", legacyArgs, `,"park":true`, full, listen.ErrSessionProtocol},
		{"nested observation", v3, "Observe", `{"query":{"application":"","cursor":"","limit":64,"wait_ms":30000}}`, `,"park":true`, full, listen.ErrSessionProtocol},
		{"own observation", v3, "ObserveOwn", legacyArgs, `,"park":true`, full, listen.ErrSessionProtocol},
		{"messages headers", messages, "Wait", headers, `,"park":true`, full, listen.ErrSessionProtocol},
		{"messages body", messages, "Wait", body, `,"park":true`, full, listen.ErrSessionProtocol},
		{"disabled messages", messages, "Wait", headers, `,"park":true`, &applicationsHost{}, wire.DispatchError("unknown_service")},
		{"disabled applications v3", v3, "ObserveOwn", legacyArgs, `,"park":true`, &applicationsHost{}, wire.DispatchError("unknown_service")},
		{"submax legacy", v2, "Observe", `{"cursor":"","wait_ms":29999}`, `,"park":true`, full, wire.DispatchError("bad_value")},
		{"overmax nested", v3, "Observe", `{"query":{"application":"","cursor":"","limit":64,"wait_ms":30001}}`, `,"park":true`, full, applications.DispatchError("bad_value")},
		{"bad headers view", messages, "Wait", `{"instance":"fixture","context":"fixture","view":"headers","after":"","revision":"","wait_ms":30000}`, `,"park":true`, full, msg.DispatchError("bad_value")},
		{"ordinary open", v3, "Open", `{}`, `,"park":true`, full, applications.DispatchError("unknown_field")},
		{"endpoint description", "abstraction.facade/endpoint@2", "Describe", `{}`, `,"park":true`, full, wire.DispatchError("unknown_field")},
		{"false park", v2, "Observe", legacyArgs, `,"park":false`, full, wire.DispatchError("bad_value")},
	} {
		t.Run(test.name, func(t *testing.T) {
			frame := []byte(fmt.Sprintf(`{"version":1,"service":%q,"method":%q,"arguments":%s%s}`, test.contract, test.method, test.args, test.suffix))
			contract, method, parked, err := wire.ParkedServiceMethod(frame)
			entered := false
			if err == nil && parked {
				var d parkedApplicationDispatcher
				d, err = test.host.parkedApplicationDispatcher(contract, nil)
				if err == nil {
					_, err = d.ExchangeParkedFrame(frame, func(*int64) (context.Context, context.CancelFunc, error) {
						entered = true
						return nil, nil, listen.ErrSessionProtocol
					})
				}
			}
			if err == nil && (contract != test.contract || method != test.method) || !errors.Is(err, test.want) {
				t.Fatalf("preflight got (%q, %q, %v), want %v", contract, method, err, test.want)
			}
			if entered != errors.Is(test.want, listen.ErrSessionProtocol) {
				t.Fatalf("transport admission reached = %t for %s.%s", entered, contract, method)
			}
			if _, _, err := wire.ServiceMethod(frame); test.suffix != "" && err == nil {
				t.Fatal("park became a valid ordinary dispatch envelope")
			}
		})
	}
	t.Run("malformed typed arguments", func(t *testing.T) {
		frame := []byte(fmt.Sprintf(`{"version":1,"service":%q,"method":"Observe","arguments":{"cursor":"","wait_ms":"30000"},"park":true}`, v2))
		d, err := full.parkedApplicationDispatcher(v2, nil)
		if err != nil {
			t.Fatal(err)
		}
		_, err = d.ExchangeParkedFrame(frame, func(*int64) (context.Context, context.CancelFunc, error) {
			t.Fatal("malformed arguments reached transport admission")
			return nil, nil, listen.ErrSessionProtocol
		})
		var refusal *wire.Refusal
		if !errors.As(err, &refusal) {
			t.Fatalf("malformed arguments lost their typed refusal: %v", err)
		}
	})
}

type parkedApplicationsFixtureTransport func([]byte) ([]byte, error)

func (f parkedApplicationsFixtureTransport) ExchangeFrame(frame []byte) ([]byte, error) {
	return f(frame)
}

func TestApplicationsParkedDispatchUsesAdmittedLifetime(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("native Program proof unavailable on this host")
	}
	_, owner, err := principal()
	if err != nil {
		t.Fatal(err)
	}
	wantServer := runtimeExpectation(t)
	for _, mode := range []struct {
		name       string
		negotiated bool
	}{{name: "incomplete host hello"}, {name: "fixture hello", negotiated: true}} {
		t.Run(mode.name, func(t *testing.T) {
			ctx, cancel := testWaitContext(t, t.Context())
			defer cancel()
			type authority struct {
				bound    bool
				deadline time.Time
				program  string
			}
			reads := make(chan authority, 1)
			directory, err := openTestApplications(privatetest.Dir(t), owner, func(ctx context.Context, subject rwire.Subject, action, resource string) (bool, error) {
				if action == ActionApplicationRead && resource == "app:fixture" {
					deadline, _ := ctx.Deadline()
					select {
					case reads <- authority{rights.BoundPeer(ctx) != nil, deadline, subject.Program}:
					default:
					}
					return subject.Account == owner, nil
				}
				return false, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			directory.descriptors["fixture"] = wire.ApplicationDescriptor{Name: "fixture", Title: "Fixture", Program: wantServer.Program}
			endpoint := fullEndpoint(t, "parked-apps-"+directory.epoch[:12])
			failures := make(chan error, 1)
			report := func(err error) {
				select {
				case failures <- err:
				default:
				}
			}
			var host *applicationsHost
			if mode.negotiated {
				listener, err := listen.ListenFramed(endpoint, listen.Program)
				if afUnixOnDarwin(endpoint) {
					assertPIDRefusal(t, err)
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				lifetime, stop := context.WithCancel(context.Background())
				host = &applicationsHost{listener: listen.SessionsWithParkedWait(listener, listen.SessionOptions{Capabilities: listen.CapabilityTimeout}),
					directory: directory, owner: owner, report: report, ctx: lifetime, cancel: stop, slots: listen.NewCallAdmission(4)}
			} else {
				host, err = listenApplications(endpoint, directory, owner, report)
				if afUnixOnDarwin(endpoint) {
					assertPIDRefusal(t, err)
					return
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			served := make(chan error, 1)
			go func() { served <- host.Serve(ctx) }()
			defer func() {
				cancel()
				if err := host.Close(); err != nil {
					t.Error(err)
				}
				select {
				case err := <-served:
					if err != nil {
						t.Error(err)
					}
				case <-testWait(t):
					t.Error("Applications server did not stop")
				}
			}()
			session, err := (listen.FrameClient{Endpoint: endpoint, Server: &wantServer}).OpenSession(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := session.Close(); err != nil {
					t.Error(err)
				}
			}()
			encodeParked := func(frame []byte) []byte {
				return append(append([]byte(nil), frame[:len(frame)-1]...), `,"park":true}`...)
			}
			client := wire.NewApplicationsClient(parkedApplicationsFixtureTransport(func(frame []byte) ([]byte, error) {
				if !mode.negotiated {
					return session.ExchangeFrameContext(ctx, encodeParked(frame))
				}
				var encoded bool
				reply, expired, err := session.ExchangeFrameParkedContext(t.Context(), frame, nil, func(ms *int64) ([]byte, error) {
					if ms != nil {
						return nil, errors.New("undated wait acquired a wire deadline")
					}
					encoded = true
					return encodeParked(frame), nil
				})
				if !encoded || expired {
					return nil, fmt.Errorf("fixture did not send an admitted park: encoded=%t expired=%t err=%v", encoded, expired, err)
				}
				return reply, err
			}))
			page, err := client.Observe("", 30000)
			if !mode.negotiated {
				if err == nil {
					t.Fatal("incomplete host accepted an injected park")
				}
				select {
				case err := <-failures:
					if !errors.Is(err, listen.ErrSessionProtocol) {
						t.Fatal(err)
					}
				case <-ctx.Done():
					t.Fatal("missing native admission refusal")
				}
				select {
				case <-reads:
					t.Fatal("an unnegotiated park entered the application reader")
				default:
				}
				return
			}
			if err != nil || page.Outcome != wire.ApplicationOutcomePage || len(page.Applications) != 1 || page.Applications[0].Descriptor.Name != "fixture" {
				t.Fatalf("parked observation: %+v, %v", page, err)
			}
			select {
			case got := <-reads:
				// Fresh Windows process evidence has its own expiration. A
				// wire wait with no timeout must outlive the ordinary call budget.
				short := !got.deadline.IsZero() && time.Until(got.deadline) <= applicationsCallBudget
				if !got.bound || short || !identity.SameSubjectProgram(got.program, wantServer.Program) {
					t.Fatalf("parked application read used the wrong caller or lifetime: %+v", got)
				}
			default:
				t.Fatal("parked observation skipped the application Rights check")
			}
		})
	}
}
