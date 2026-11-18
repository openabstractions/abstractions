package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstraction-identity/listen"
)

const openCodeHeadersMethod = "notifications/openabstractions/headers"

type openCodeHeadersOptIn struct {
	Watch      string `json:"watch"`
	AdapterKey string `json:"adapter_key"`
	Stop       bool   `json:"stop"`
}

func (s *agentStdio) stopOpenCodeHeaders(key string) {
	s.outMu.Lock()
	defer s.outMu.Unlock()
	if s.headersWatch != nil && s.headersWatch.key == key {
		s.endHeadersWatchLocked("")
	}
}

func includesOpenCodeHeadersWatch(raw json.RawMessage) bool {
	var args map[string]json.RawMessage
	_ = json.Unmarshal(raw, &args)
	_, present := args["headers_watch"]
	return present
}

type openCodeHeadersWatch struct {
	key  string
	stop context.CancelFunc
}

// Called under outMu, also the lock that transfers the host's output.
func (s *agentStdio) endHeadersWatchLocked(state string) {
	if watch := s.headersWatch; watch != nil {
		s.headersWatch = nil
		watch.stop()
		if state != "" {
			s.writeHeadersHintLocked(watch.key, state)
		}
	}
}

func (s *agentStdio) writeHeadersHintLocked(key, state string) {
	line, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "method": openCodeHeadersMethod,
		"params": map[string]string{"watch": key, "state": state},
	})
	// A hint carries no result. Closed stdout also retires this helper.
	_, _ = s.hostOut.Write(append(line, '\n'))
}

// A closed native stream permits a fresh read-only admission. Trust and
// caller cancellation errors must keep their original terminal outcome.
func (b *messagesBackend) rebindOpenCodeHeaders(ctx context.Context, receiver *messagesBackend, s *agentStdio, watch *openCodeHeadersWatch, err error) {
	if !listen.CallerClosed(err) || errors.Is(err, listen.ErrServerUntrusted) ||
		errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return
	}
	b.chatMu.Lock()
	current := b.chatReceiver == receiver
	b.chatMu.Unlock()
	if !current || chatReceivingPresence(ctx, b) != nil || chatReceivingPresence(ctx, receiver) != nil {
		return
	}
	s.outMu.Lock()
	defer s.outMu.Unlock()
	if s.headersWatch == watch && ctx.Err() == nil {
		s.endHeadersWatchLocked("rebind")
	}
}

// The first call observes the real marked encoding selected by the verified
// FrameSession. A declined hello completes one ordinary zero-bound read.
type openCodeHeadersSession struct {
	wire.MessagesSessionTransport
	selected chan struct{}
}

func (s *openCodeHeadersSession) ExchangeFrameParkedContext(ctx context.Context, frame []byte,
	timed func(int64) ([]byte, error), park func(*int64) ([]byte, error),
) ([]byte, bool, error) {
	return s.MessagesSessionTransport.ExchangeFrameParkedContext(ctx, frame, timed, func(budget *int64) ([]byte, error) {
		out, err := park(budget)
		if err == nil && s.selected != nil {
			close(s.selected)
			s.selected = nil
		}
		return out, err
	})
}

func (b *messagesBackend) startOpenCodeHeaders(lifetime, call context.Context, s *agentStdio, receiver *messagesBackend, key string) bool {
	if call.Err() != nil {
		return false
	}
	if b.status == nil || b.status.admission == nil || receiver.status == nil || receiver.status.admission == nil {
		return false
	}
	ctx, stop := context.WithCancel(lifetime)
	watch := &openCodeHeadersWatch{key: key, stop: stop}
	s.outMu.Lock()
	if s.routeMoved.Load() || s.headersWatch != nil {
		s.outMu.Unlock()
		stop()
		return false
	}
	s.headersWatch = watch
	s.outMu.Unlock()

	_, until := agentAdmissionUntil(call)
	setup, finish := context.WithDeadline(call, until)
	defer finish()
	stopSetup := context.AfterFunc(setup, stop)
	selected, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		defer func() {
			s.outMu.Lock()
			defer s.outMu.Unlock()
			if s.headersWatch == watch {
				s.endHeadersWatchLocked("ended")
			}
		}()
		ctx, releaseSource, admitted := b.status.admission.begin(ctx)
		defer releaseSource()
		if !admitted {
			return
		}
		ctx, releaseReceiver, admitted := receiver.status.admission.begin(ctx)
		defer releaseReceiver()
		if !admitted {
			return
		}
		if b.asksAnswering {
			observer, err := b.openResponderObserve(setup, ctx)
			if err != nil {
				if !errors.Is(err, errOpenCodeAsksObserveLegacy) && setup.Err() == nil && ctx.Err() == nil {
					log.Print("OpenCode delegated Asks event source did not open")
				}
				return
			}
			asksDone := make(chan struct{})
			go func() {
				defer close(asksDone)
				defer stop()
				defer observer.Close()
				err := b.relayOpenCodeAsksChanges(observer, s, watch)
				b.rebindOpenCodeHeaders(ctx, receiver, s, watch, err)
			}()
			defer func() {
				stop()
				<-asksDone
			}()
		}
		session, err := b.openHeaders(ctx)
		if err != nil {
			return
		}
		defer session.Close()
		binding := &openCodeHeadersSession{MessagesSessionTransport: session, selected: selected}
		c := wire.NewMessagesSessionClient(ctx, binding)
		page, err := c.Wait("", receiver.contextName, wire.ViewHeaders, "", "", 0)
		for err == nil && page.Outcome == wire.OutcomePage && ctx.Err() == nil {
			next, parked, err := c.WaitHeadersWithFallback(receiver.contextName, page, 0)
			if err != nil {
				b.rebindOpenCodeHeaders(ctx, receiver, s, watch, err)
				return
			}
			if !parked || next.Outcome != wire.OutcomePage || ctx.Err() != nil {
				return
			}
			if next.Revision == page.Revision {
				// With no caller cutoff a healthy park has no unchanged
				// completion. Do not spin on an incompatible receiver.
				return
			}
			s.outMu.Lock()
			if s.headersWatch == watch {
				s.writeHeadersHintLocked(watch.key, "changed")
			}
			s.outMu.Unlock()
			page = next
		}
	}()
	select {
	case <-selected:
		if stopSetup() && setup.Err() == nil && ctx.Err() == nil {
			return true
		}
	case <-setup.Done():
	case <-done:
	}
	stopSetup()
	stop()
	return false
}
