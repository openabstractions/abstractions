package agentconn

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"

	waitwire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/responderwait"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/handover"
)

// hostWakeReceipt reserves a wake ticket for a host chat whose id the host
// gave.
func hostWakeReceipt(ctx context.Context, application, nativeContext, session string) (*wakeTicketState, error) {
	if !validChatBindingID(session) {
		return nil, errors.New("durable wake binding unavailable")
	}
	return chatWakeReceiptWithRandom(ctx, application, nativeContext, session, rand.Reader)
}

type parkedHeadersFixture struct {
	started chan error
	closed  chan struct{}
}

func (*parkedHeadersFixture) parkedBinding() error { return nil }

func (*parkedHeadersFixture) wait(ctx context.Context, _, revision string, waitMs int64) (wire.Page, error) {
	if _, ok := ctx.Deadline(); !ok || revision != "" || waitMs != 0 {
		return wire.Page{}, fmt.Errorf("seed needs the bounded initial Headers observation")
	}
	return wire.Page{Outcome: wire.OutcomePage, Revision: "r1"}, nil
}

func (s *parkedHeadersFixture) waitHeaders(ctx context.Context, _ string, page wire.Page, fallback int64) (wire.Page, bool, error) {
	if _, ok := ctx.Deadline(); ok || page.Revision != "r1" || fallback != 0 {
		s.started <- fmt.Errorf("the parked watch inherited an ordinary deadline or wrong seed")
	} else {
		s.started <- nil
	}
	<-ctx.Done()
	return wire.Page{}, true, ctx.Err()
}

func (s *parkedHeadersFixture) Close() error {
	close(s.closed)
	return nil
}

// answeredPing is a mute child's stdin: it answers the hand-over's ping once
// on answer and passes every other line on.
type answeredPing struct {
	io.WriteCloser
	answer *io.PipeWriter
}

func (p answeredPing) Write(line []byte) (int, error) {
	var message handover.RPC
	if json.Unmarshal(line, &message) != nil || message.Method != "ping" {
		return p.WriteCloser.Write(line)
	}
	go func() {
		_, _ = fmt.Fprintf(p.answer, "{\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":{}}\n", message.ID)
		_ = p.answer.Close()
	}()
	return len(line), nil
}

// lockedBuffer is a host's stdout the relay and the test share.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) Bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]byte(nil), b.buf.Bytes()...)
}

type asksSignal struct {
	ctx     context.Context
	change  <-chan struct{}
	advance func()
}

func (s asksSignal) Observe(cursor string, waitMs int64) (waitwire.WaitingChange, error) {
	switch {
	case cursor == "" && waitMs == 0:
		return waitwire.WaitingChange{Outcome: waitwire.OutcomePage, Next: "r1"}, nil
	case cursor == "r1" && waitMs == asksObserveMaxMs:
		select {
		case <-s.change:
			s.advance()
			return waitwire.WaitingChange{Outcome: waitwire.OutcomePage, Next: "r2"}, nil
		case <-s.ctx.Done():
			return waitwire.WaitingChange{}, s.ctx.Err()
		}
	case cursor == "r2" && waitMs == asksObserveMaxMs:
		<-s.ctx.Done()
		return waitwire.WaitingChange{}, s.ctx.Err()
	default:
		return waitwire.WaitingChange{}, fmt.Errorf("unexpected Observe cursor/budget %q/%d", cursor, waitMs)
	}
}

func (asksSignal) ListWaiting(string, int64) (waitwire.WaitingPage, error) {
	return waitwire.WaitingPage{Outcome: waitwire.OutcomePage, Complete: true}, nil
}

type asksFixtureSession struct {
	*fixtureResponderObserveSession
}

func (asksFixtureSession) parkedBinding() error { return nil }
