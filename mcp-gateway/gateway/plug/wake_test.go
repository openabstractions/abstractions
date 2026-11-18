package plug

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
)

// outcomeHost answers Program and TurnCommand with the errors a case sets.
type outcomeHost struct {
	turnHost
	version    string
	programErr error
	turnErr    error
	// goneInTurn removes the program during TurnCommand.
	goneInTurn bool
}

func (h *outcomeHost) Program(context.Context) (Program, error) {
	return Program{Path: "agent.exe", Install: "agent", Version: h.version}, h.programErr
}
func (h *outcomeHost) TurnCommand(context.Context, Turn) (Command, error) {
	if h.goneInTurn {
		h.programErr = ErrNotFound
	}
	return Command{Program: "agent.exe"}, h.turnErr
}

// TestWakeAnswersTypedOutcomes: the wake verb decodes a WakeRequest, applies
// the plug's tested range and answers each WakeOutcome with its reason
// through the instance's framed channel.
func TestWakeAnswersTypedOutcomes(t *testing.T) {
	panel := registration.PanelManifest{Name: "agent",
		AgentHost: &registration.AgentHost{Tested: &registration.TestedVersions{Lowest: "1.0", Highest: "1.9"}},
		Wake:      &registration.AgentWake{LimitsHostTools: true}}
	request := func(limit bool) map[string]any {
		return map[string]any{"context": "ctx", "pointer": "p1", "chat": map[string]any{"chat_id": "chat-1"}, "limit_host_tools": limit}
	}
	cases := []struct {
		name     string
		host     outcomeHost
		panel    registration.PanelManifest
		start    error
		payload  any
		outcome  applications.HostActivationOutcome
		reason   string
		launched bool
	}{
		{name: "accepted inside tested", host: outcomeHost{version: "1.2"}, panel: panel, payload: request(true), outcome: applications.HostActivationOutcomeApplied, launched: true},
		{name: "accepted outside tested without the limit", host: outcomeHost{version: "2.0"}, panel: panel, payload: request(false), outcome: applications.HostActivationOutcomeApplied, launched: true},
		{name: "untested", host: outcomeHost{version: "2.0"}, panel: panel, payload: request(true), outcome: applications.HostActivationOutcomeRefused, reason: "unsupported:untested"},
		{name: "unread version", host: outcomeHost{}, panel: panel, payload: request(true), outcome: applications.HostActivationOutcomeRefused, reason: "unsupported:untested"},
		{name: "host_tools", host: outcomeHost{version: "1.2"}, panel: registration.PanelManifest{Name: "agent", AgentHost: panel.AgentHost}, payload: request(true), outcome: applications.HostActivationOutcomeRefused, reason: "unsupported:host_tools"},
		{name: "no_turn", host: outcomeHost{version: "1.2", turnErr: ErrUnsupported}, panel: panel, payload: request(true), outcome: applications.HostActivationOutcomeRefused, reason: "unsupported:no_turn"},
		{name: "program", host: outcomeHost{programErr: ErrNotFound}, panel: panel, payload: request(true), outcome: applications.HostActivationOutcomeRefused, reason: "not_found:program"},
		{name: "chat", host: outcomeHost{version: "1.2", turnErr: ErrNotFound}, panel: panel, payload: request(true), outcome: applications.HostActivationOutcomeRefused, reason: "not_found:chat"},
		{name: "program gone during the turn", host: outcomeHost{version: "1.2", turnErr: ErrNotFound, goneInTurn: true}, panel: panel, payload: request(true), outcome: applications.HostActivationOutcomeRefused, reason: "not_found:program"},
		{name: "busy host waits", host: outcomeHost{version: "1.2", turnErr: ErrBusy}, panel: panel, payload: request(true), outcome: applications.HostActivationOutcomeUnavailable, reason: "unavailable:busy"},
		{name: "unavailable host starts no turn", host: outcomeHost{version: "1.2", turnErr: ErrUnavailable}, panel: panel, payload: request(true), outcome: applications.HostActivationOutcomeUnavailable, reason: "unavailable:not_started"},
		{name: "turn did not start", host: outcomeHost{version: "1.2"}, panel: panel, start: errors.New("no such program"), payload: request(true), outcome: applications.HostActivationOutcomeUnavailable, reason: "unavailable"},
		{name: "invalid", host: outcomeHost{version: "1.2"}, panel: panel, payload: map[string]any{"context": "ctx", "pointer": "p1"}, outcome: applications.HostActivationOutcomeRefused, reason: "invalid"},
	}
	for n := range cases {
		c := &cases[n]
		t.Run(c.name, func(t *testing.T) {
			launched := false
			i := &plugInstance{host: &c.host, instance: "inst-1", policy: panelWakePolicy(c.panel), application: testApplication, state: t.TempDir(),
				start: func(context.Context, Command) error { launched = true; return c.start }}
			arguments, _ := json.Marshal(c.payload)
			raw, ok := i.call(t.Context(), wakeVerb, arguments)
			if !ok {
				t.Fatal("the instance does not serve the wake verb")
			}
			got, err := applications.DecodeHostActivationResult(raw)
			if err != nil || got.Outcome != c.outcome || got.Reason != c.reason || launched != c.launched && c.start == nil {
				t.Fatalf("wake = %+v %v, launched %v; want %s %q", got, err, launched, c.outcome, c.reason)
			}
		})
	}
	// A turn that did not start gives its ticket back: the repeat of that
	// wake mints again and starts the turn. A repeat of a started turn's
	// wake answers accepted without a second turn.
	starts, fail := 0, errors.New("no such program")
	i := &plugInstance{host: &outcomeHost{version: "1.2"}, instance: "inst-1", policy: panelWakePolicy(panel), application: testApplication, state: t.TempDir(),
		start: func(context.Context, Command) error { starts++; return fail }}
	arguments, _ := json.Marshal(request(true))
	for n, want := range []applications.HostActivationOutcome{applications.HostActivationOutcomeUnavailable, applications.HostActivationOutcomeApplied, applications.HostActivationOutcomeApplied} {
		raw, _ := i.call(t.Context(), wakeVerb, arguments)
		got, err := applications.DecodeHostActivationResult(raw)
		if err != nil || got.Outcome != want || starts != min(n+1, 2) {
			t.Fatalf("wake %d = %+v %v after %d starts; want %s", n, got, err, starts, want)
		}
		fail = nil
	}
}

// testApplication is the plug application the tests mint wake tickets for.
const testApplication = "oa-example-agent"

// cancellingHost ends its caller's wake while TurnCommand runs.
type cancellingHost struct {
	outcomeHost
	cancel context.CancelFunc
}

func (h *cancellingHost) TurnCommand(ctx context.Context, turn Turn) (Command, error) {
	if h.cancel != nil {
		h.cancel()
		h.cancel = nil
		return Command{}, ErrUnavailable
	}
	return h.outcomeHost.TurnCommand(ctx, turn)
}

// TestWakeEndedByItsCallerGivesItsTicketBack: a wake whose caller ends
// before the turn starts gives its ticket back, so the repeat of that wake
// starts the turn.
func TestWakeEndedByItsCallerGivesItsTicketBack(t *testing.T) {
	panel := registration.PanelManifest{Name: "agent",
		AgentHost: &registration.AgentHost{Tested: &registration.TestedVersions{Lowest: "1.0", Highest: "1.9"}},
		Wake:      &registration.AgentWake{LimitsHostTools: true}}
	arguments, _ := json.Marshal(map[string]any{"context": "ctx", "pointer": "p1", "chat": map[string]any{"chat_id": "chat-1"}, "limit_host_tools": true})
	first, cancel := context.WithCancel(t.Context())
	defer cancel()
	host := &cancellingHost{outcomeHost: outcomeHost{version: "1.2"}, cancel: cancel}
	starts := 0
	i := &plugInstance{host: host, instance: "inst-1", policy: panelWakePolicy(panel), application: testApplication, state: t.TempDir(),
		start: func(context.Context, Command) error { starts++; return nil }}
	raw, _ := i.call(first, wakeVerb, arguments)
	if got, err := applications.DecodeHostActivationResult(raw); err != nil || got.Outcome == applications.HostActivationOutcomeApplied || starts != 0 {
		t.Fatalf("ended wake = %+v %v after %d starts", got, err, starts)
	}
	raw, _ = i.call(t.Context(), wakeVerb, arguments)
	if got, err := applications.DecodeHostActivationResult(raw); err != nil || got.Outcome != applications.HostActivationOutcomeApplied || starts != 1 {
		t.Fatalf("repeated wake = %+v %v after %d starts; want one turn", got, err, starts)
	}
}
