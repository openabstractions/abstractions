package agentconn

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/handover"
	"net"
	"testing"

	waitwire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/responderwait"
	"github.com/openabstractions/abstraction-identity/listen"
)

// The first Observe is a seed. After a successful parked reply an aged
// session can return closed on the next ordinary frame.
type retiringOpenCodeAsksFixture struct {
	*fixtureResponderObserveSession
	ordinary int
}

func (s *retiringOpenCodeAsksFixture) ExchangeFrameContext(ctx context.Context, frame []byte) ([]byte, error) {
	s.ordinary++
	if s.ordinary > 1 {
		return nil, net.ErrClosed
	}
	return s.fixtureResponderObserveSession.ExchangeFrameContext(ctx, frame)
}

func TestOpenCodeFirstAsksChangeRebindsOnlyOnCurrentClosedSession(t *testing.T) {
	const watchKey = "123456789012345678901234567890ab"
	call := testCaller(t)
	deadline, _ := call.Deadline()
	status := func() *messagesInboxStatus {
		return &messagesInboxStatus{admission: confirmedAdmission(deadline)}
	}
	receiver := &messagesBackend{status: status()}
	b := &messagesBackend{status: status(), chatReceiver: receiver}
	ctx, stop := context.WithCancel(call)
	defer stop()
	host := &bytes.Buffer{}
	watch := &openCodeHeadersWatch{key: watchKey, stop: stop}
	stdio := newAgentStdio(eofReader{}, host, nil, nil, false, nil)
	stdio.headersWatch = watch
	for _, nonRetryable := range []error{context.Canceled, errors.Join(net.ErrClosed, listen.ErrServerUntrusted)} {
		b.rebindOpenCodeHeaders(ctx, receiver, stdio, watch, nonRetryable)
	}
	b.rebindOpenCodeHeaders(ctx, receiver, stdio, new(openCodeHeadersWatch), net.ErrClosed)
	if host.Len() != 0 || ctx.Err() != nil {
		t.Fatal("a stale token or terminal proof failure requested a rebind")
	}
	handler := &responderObserveFixture{t: t, steps: []responderObserveStep{
		{outcome: waitwire.OutcomePage, next: "original"},
		{cursor: "original", waitMs: 30000, outcome: waitwire.OutcomePage, next: "first-change"},
	}}
	session := &retiringOpenCodeAsksFixture{fixtureResponderObserveSession: &fixtureResponderObserveSession{
		ResponderWaitDispatcher: &waitwire.ResponderWaitDispatcher{HandlerFor: func(context.Context) waitwire.ResponderWait { return handler }},
		negotiated:              true,
	}}
	o := &openCodeAsksObserver{session: session, owner: ctx, stop: stop}
	defer o.Close()
	var err error
	o.cursor, err = o.seed(ctx)
	if err != nil {
		t.Fatal(err)
	}
	err = b.relayOpenCodeAsksChanges(o, stdio, watch)
	if !errors.Is(err, net.ErrClosed) || len(handler.steps) != 0 || session.parked != 1 || host.Len() != 0 {
		t.Fatalf("the first change did not reach a closed ListWaiting read without emitting a hint: %v", err)
	}
	b.rebindOpenCodeHeaders(ctx, receiver, stdio, watch, err)
	b.rebindOpenCodeHeaders(ctx, receiver, stdio, watch, err)
	var frame handover.RPC
	var params map[string]string
	if ctx.Err() == nil || json.Unmarshal(host.Bytes(), &frame) != nil || frame.Method != openCodeHeadersMethod ||
		json.Unmarshal(frame.Params, &params) != nil || params["watch"] != watchKey || params["state"] != "rebind" || len(params) != 2 {
		t.Fatal("the current closed session did not retire once with a content-free rebind hint")
	}
}
