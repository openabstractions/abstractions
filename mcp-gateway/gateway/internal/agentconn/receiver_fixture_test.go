package agentconn

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstraction-identity/listen"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

type receiverTestWatch func(context.Context, gateway.MessagesWatchInput) (gateway.MessagesWatchResult, error)

func (f receiverTestWatch) MessagesWatch(ctx context.Context, in gateway.MessagesWatchInput) (gateway.MessagesWatchResult, error) {
	return f(ctx, in)
}

func receiverTestBinding(t *testing.T) receiverBinding {
	t.Helper()
	return receiverBinding{context: "native-11111111111111111111111111111111", thread: "01a10a6d-d9f4-7c61-9e33-4fe29defa7c6", current: func(context.Context) error { return nil }}
}

type suspensionWatchPeer struct {
	*statusMessagesProbe
	ctx                         context.Context
	reads                       *atomic.Int32
	entered, cancelled, release chan struct{}
	mode, contextName           string
}

func (p *suspensionWatchPeer) Wait(string, string, wire.View, string, string, int64) (wire.Page, error) {
	if p.reads.Add(1) == 1 {
		close(p.entered)
		<-p.ctx.Done()
		close(p.cancelled)
		<-p.release
		switch p.mode {
		case "trust":
			return wire.Page{}, errors.Join(p.ctx.Err(), listen.ErrServerUntrusted)
		case "forbidden":
			return wire.Page{Outcome: wire.OutcomeForbidden}, nil
		case "malformed":
			return wire.Page{Outcome: wire.OutcomePage, Revision: "same", PendingUntilUnixMs: -1}, nil
		}
		return wire.Page{}, p.ctx.Err()
	}
	return wire.Page{Outcome: wire.OutcomePage, Revision: "same", Wake: "0001", PendingUntilUnixMs: time.Now().Add(fixturePendingSpan).UnixMilli()}, nil
}

// fixturePendingSpan is how long the probe's page says its wake stays
// pending: data in the answer, longer than any test waits on it.
const fixturePendingSpan = time.Minute

type concurrentNativeProbe struct {
	*messagesProbe
	ctx         context.Context
	entered     chan struct{}
	contextName string
}

func (p *concurrentNativeProbe) Wait(_, _ string, view wire.View, _, _ string, _ int64) (wire.Page, error) {
	if view == wire.ViewHeaders {
		close(p.entered)
		<-p.ctx.Done()
		return wire.Page{}, p.ctx.Err()
	}
	return wire.Page{Outcome: wire.OutcomePage, Messages: []wire.Message{{Header: wire.Header{MessageID: "question-5", From: "app:sender", FromContext: "source", To: "app:example-integration", Context: p.contextName, Kind: wire.KindQuestion, ContextID: "thread", ExpiresUnixMs: 2000}, IdempotencyKey: "question-key", Body: "untrusted data"}}}, nil
}

// runInboxReceiver runs one receiver from a fresh read position.
func runInboxReceiver(ctx context.Context, binding receiverBinding, watch gateway.MessagesWatchBackend, run setupRunner, now func() time.Time, pause func(context.Context, time.Duration) error) error {
	return runInboxReceiverProgress(ctx, binding, watch, run, now, pause, new(receiverProgress))
}
