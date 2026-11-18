package agentconn

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	waitwire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/responderwait"
	"github.com/openabstractions/abstraction-identity/listen"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/handover"
)

type responderObserveStep struct {
	cursor  string
	waitMs  int64
	outcome waitwire.Outcome
	next    string
	list    bool
	arrival func()
}

type responderObserveFixture struct {
	t     *testing.T
	steps []responderObserveStep
}

func (f *responderObserveFixture) take() responderObserveStep {
	f.t.Helper()
	if len(f.steps) == 0 {
		f.t.Fatal("unexpected responder exchange")
	}
	step := f.steps[0]
	f.steps = f.steps[1:]
	return step
}

func (f *responderObserveFixture) Observe(cursor string, waitMs int64) (waitwire.WaitingChange, error) {
	step := f.take()
	if step.list || cursor != step.cursor || waitMs != step.waitMs {
		f.t.Fatalf("wrong Observe sequence: got %q/%d, expected %+v", cursor, waitMs, step)
	}
	if step.arrival != nil {
		step.arrival()
	}
	return waitwire.WaitingChange{Outcome: step.outcome, Next: step.next}, nil
}

func (f *responderObserveFixture) ListWaiting(cursor string, limit int64) (waitwire.WaitingPage, error) {
	step := f.take()
	if !step.list || cursor != "" || limit != 64 {
		f.t.Fatalf("expected a fresh ListWaiting after the change: %q/%d %+v", cursor, limit, step)
	}
	return waitwire.WaitingPage{Outcome: step.outcome, Complete: step.outcome == waitwire.OutcomePage}, nil
}

type fixtureResponderObserveSession struct {
	*waitwire.ResponderWaitDispatcher
	negotiated bool
	parked     int
}

func (s *fixtureResponderObserveSession) ExchangeFrameParkedContext(ctx context.Context, frame []byte,
	_ func(int64) ([]byte, error), park func(*int64) ([]byte, error),
) ([]byte, bool, error) {
	if !s.negotiated {
		reply, err := s.ExchangeFrameContext(ctx, frame)
		return reply, false, err
	}
	s.parked++
	encoded, err := park(nil)
	if err != nil {
		return nil, false, err
	}
	reply, err := s.ExchangeParkedFrame(encoded, func(wireBudget *int64) (context.Context, context.CancelFunc, error) {
		if wireBudget != nil {
			return nil, nil, errors.New("park invented a wire budget")
		}
		call, done := context.WithCancel(ctx)
		return call, done, nil
	})
	return reply, false, err
}

func (*fixtureResponderObserveSession) Close() error { return nil }

func TestOpenCodeAsksObserveConfirmsBeforeHint(t *testing.T) {
	for _, mode := range []string{"negotiated", "cap-only", "rights-revoked-before-list"} {
		t.Run(mode, func(t *testing.T) {
			steps := []responderObserveStep{{outcome: waitwire.OutcomePage, next: "original"}}
			if mode == "cap-only" {
				steps = append(steps, responderObserveStep{cursor: "original", waitMs: 30000, outcome: waitwire.OutcomePage, next: "original"})
			}
			steps = append(steps, responderObserveStep{cursor: "original", waitMs: 30000, outcome: waitwire.OutcomePage, next: "changed"})
			wantHints := 0
			if mode == "rights-revoked-before-list" {
				steps = append(steps, responderObserveStep{list: true, outcome: waitwire.OutcomeForbidden},
					responderObserveStep{cursor: "changed", waitMs: 30000, outcome: waitwire.OutcomeForbidden})
			} else {
				steps = append(steps,
					responderObserveStep{list: true, outcome: waitwire.OutcomePage},
					responderObserveStep{cursor: "changed", waitMs: 30000, outcome: waitwire.OutcomeGap},
					responderObserveStep{outcome: waitwire.OutcomePage, next: "new-epoch"},
					responderObserveStep{list: true, outcome: waitwire.OutcomePage},
					responderObserveStep{cursor: "new-epoch", waitMs: 30000, outcome: waitwire.OutcomeForbidden},
				)
				wantHints = 2
			}
			handler := &responderObserveFixture{t: t, steps: steps}
			session := &fixtureResponderObserveSession{
				ResponderWaitDispatcher: &waitwire.ResponderWaitDispatcher{HandlerFor: func(context.Context) waitwire.ResponderWait { return handler }},
				negotiated:              mode != "cap-only",
			}
			owner, stop := context.WithCancel(t.Context())
			observer := &openCodeAsksObserver{session: session, owner: owner, stop: stop}
			defer observer.Close()
			var err error
			observer.cursor, err = observer.seed(owner)
			if err != nil {
				t.Fatal(err)
			}
			hints := 0
			err = observer.follow(func(_ context.Context, waiting *waitwire.WaitingPage) {
				if waiting.Outcome == waitwire.OutcomePage {
					hints++
				}
			})
			if err == nil || !strings.Contains(err.Error(), "forbidden") || hints != wantHints || len(handler.steps) != 0 {
				t.Fatalf("hints = %d, remaining operations = %d, error = %v", hints, len(handler.steps), err)
			}
			if session.negotiated != (session.parked > 0) {
				t.Fatal("wire wait did not follow real session mode")
			}
		})
	}
}

func TestOpenCodeAsksObserveClassifiesOnlyTypedOldMethod(t *testing.T) {
	old := &waitwire.ServiceError{Code: waitwire.ServiceErrorCodeUnknownMethod}
	if !olderResponderObserve(old) {
		t.Fatal("an earlier ResponderWait lost its bounded fallback")
	}
	for _, err := range []error{
		errors.New("unknown_method"),
		&waitwire.ServiceError{Code: waitwire.ServiceErrorCodeUnknownService},
		listen.ErrServerUntrusted,
		errors.Join(old, listen.ErrServerUntrusted),
	} {
		if olderResponderObserve(err) {
			t.Fatalf("false legacy fallback on %v", err)
		}
	}
}

func TestOpenCodeChoiceObserveUpdatesExistingWakeAndHintsCurrentRelay(t *testing.T) {
	const watchKey = "123456789012345678901234567890ab"
	const choiceID = "private-fixture-choice"
	responder := &asksWakeResponder{}
	owner, stop := context.WithCancel(t.Context())
	defer stop()
	backend := &messagesBackend{
		asksAnswering: true,
		asksAccess:    func(context.Context) (string, error) { return "permitted", nil },
		responder:     func(context.Context) (gateway.AsksResponder, error) { return responder, nil },
	}
	var before gateway.WatchMetadata
	backend.readAsksWake(owner, &before)
	if before.AsksWake != "" {
		t.Fatal("empty Asks snapshot produced a wake")
	}
	handler := &responderObserveFixture{t: t, steps: []responderObserveStep{
		{outcome: waitwire.OutcomePage, next: "original"},
		{cursor: "original", waitMs: 30000, outcome: waitwire.OutcomePage, next: "choice-changed",
			arrival: func() {
				responder.choices = []asks.AnswerableChoice{{ID: choiceID}}
				responder.questionOutcome = asks.OperatorPageOutcomeForbidden
			}},
		{list: true, outcome: waitwire.OutcomeUnavailable}, // An unrelated unavailable view must not hide the Choice.
		{cursor: "choice-changed", waitMs: 30000, outcome: waitwire.OutcomeForbidden},
	}}
	session := &fixtureResponderObserveSession{
		ResponderWaitDispatcher: &waitwire.ResponderWaitDispatcher{HandlerFor: func(context.Context) waitwire.ResponderWait { return handler }},
		negotiated:              true,
	}
	observer := &openCodeAsksObserver{session: session, owner: owner, stop: stop}
	defer observer.Close()
	var err error
	observer.cursor, err = observer.seed(owner)
	if err != nil {
		t.Fatal(err)
	}
	host := &bytes.Buffer{}
	watch := &openCodeHeadersWatch{key: watchKey, stop: stop}
	stdio := newAgentStdio(eofReader{}, host, nil, nil, false, nil)
	stdio.headersWatch = watch
	if err := backend.relayOpenCodeAsksChanges(observer, stdio, watch); err == nil || !strings.Contains(err.Error(), "forbidden") {
		t.Fatalf("the revoked observer did not end: %v", err)
	}
	if backend.asksWake.seen["choice:"+choiceID] == 0 || len(handler.steps) != 0 {
		t.Fatal("the runtime's choice-only event did not reach the existing Asks snapshot")
	}
	var hint handover.RPC
	var fields map[string]string
	if bytes.Contains(host.Bytes(), []byte(choiceID)) || json.Unmarshal(host.Bytes(), &hint) != nil ||
		hint.Method != openCodeHeadersMethod || len(hint.ID) != 0 ||
		json.Unmarshal(hint.Params, &fields) != nil || len(fields) != 2 || fields["watch"] != watchKey || fields["state"] != "changed" {
		t.Fatal("choice event did not produce exactly one content-free hint")
	}
}
