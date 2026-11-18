package agentconn

import (
	"context"
	"errors"
	chatpresence "github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/presence"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-identity/listen"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

const codexHeadersLegacyWaitMs = 25000

type codexHeadersSession interface {
	wait(context.Context, string, string, int64) (wire.Page, error)
	waitHeaders(context.Context, string, wire.Page, int64) (wire.Page, bool, error)
	Close() error
}

type codexHeadersFactory func(call, lifetime context.Context) (codexHeadersSession, error)

type codexHeadersHelloError struct{ cause error }

func (e *codexHeadersHelloError) Error() string { return e.cause.Error() }
func (e *codexHeadersHelloError) Unwrap() error { return e.cause }

type nativeCodexHeaders struct {
	*listen.FrameSession
	stop context.CancelFunc
}

func (s nativeCodexHeaders) Close() error {
	defer s.stop()
	return s.FrameSession.Close()
}

func (s nativeCodexHeaders) wait(ctx context.Context, name, revision string, waitMs int64) (wire.Page, error) {
	return wire.NewMessagesSessionClient(ctx, s.FrameSession).Wait("", name, wire.ViewHeaders, "", revision, waitMs)
}

func (s nativeCodexHeaders) waitHeaders(ctx context.Context, name string, previous wire.Page, fallbackMs int64) (wire.Page, bool, error) {
	return wire.NewMessagesSessionClient(ctx, s.FrameSession).WaitHeadersWithFallback(name, previous, fallbackMs)
}

func newCodexHeadersFactory(machine *client.Machine) codexHeadersFactory {
	return func(call, lifetime context.Context) (codexHeadersSession, error) {
		transport, err := nativeMessagesTransport(call, machine)
		if err != nil {
			return nil, err
		}
		// A declined hello bit uses an ordinary exchange. Retain the same
		// bounded Watch budget there when the caller supplied no deadline.
		// Negotiated parked exchanges ignore this ordinary fallback budget.
		transport.Timeout = messagesWatchBudget
		// The opening operation can cancel the hello. After it completes, the
		// verified session and parked waits follow only the admitted lifetime.
		owned, stop := context.WithCancel(lifetime)
		stopOpening := context.AfterFunc(call, stop)
		session, err := transport.OpenSession(owned)
		if !stopOpening() || call.Err() != nil {
			stop()
			if session != nil {
				err = errors.Join(err, session.Close())
			}
			return nil, errors.Join(call.Err(), err)
		}
		if err != nil {
			stop()
			return nil, &codexHeadersHelloError{cause: err}
		}
		return nativeCodexHeaders{FrameSession: session, stop: stop}, nil
	}
}

// codexInboxHeaders is owned by the synchronous receiver for one native
// chat. Its previous Page is accepted only on its own physical session and
// admission. The external Messages watch and queue preflight keep their
// ordinary authenticated read paths.
type codexInboxHeaders struct {
	owner    context.Context
	chat     *messagesBackend
	session  codexHeadersSession
	admitted context.Context
	finish   func()
	instance string
	previous wire.Page
	rearm    bool
}

func (w *codexInboxHeaders) close() {
	if w.session != nil {
		_ = w.session.Close()
		w.finish()
	}
	w.session, w.admitted, w.finish = nil, nil, nil
	w.instance, w.previous, w.rearm = "", wire.Page{}, false
}

func (w *codexInboxHeaders) starting(ctx context.Context) error {
	gate := w.chat.status.admission
	admitted, finish, ok := gate.Begin(w.owner)
	if !ok {
		return errCodexReceivingSuspended
	}
	instance := w.chat.inboxInstance()
	session, err := w.chat.codexHeaders(ctx, admitted)
	if err != nil {
		cause := err
		var hello *codexHeadersHelloError
		if errors.As(err, &hello) {
			cause = hello.cause
		}
		if ctx.Err() == nil && context.Cause(admitted) == chatpresence.ErrSuspended && agentPresenceCompletion(cause, true) == nil {
			err = errCodexReceivingSuspended
		}
		finish()
		return err
	}
	w.session, w.admitted, w.finish, w.instance = session, admitted, finish, instance
	return nil
}

func (w *codexInboxHeaders) current() bool {
	return w.session != nil && w.admitted.Err() == nil && w.chat.status.admission.Current() &&
		w.instance != "" && w.instance == w.chat.inboxInstance()
}

func (w *codexInboxHeaders) MessagesWatch(ctx context.Context, in gateway.MessagesWatchInput) (gateway.MessagesWatchResult, error) {
	w.rearm = false
	if w.chat.codexHeaders == nil {
		return w.chat.messagesWatch(ctx, in)
	}
	failure := func(uncertain string, err error) gateway.MessagesWatchResult {
		if w.admitted != nil && ctx.Err() == nil && context.Cause(w.admitted) == chatpresence.ErrSuspended && agentPresenceCompletion(err, true) == nil {
			return gateway.MessagesWatchResult{Page: wire.Page{Outcome: wire.OutcomeUnavailable}}
		}
		outcome, _ := wire.ParseOutcome(messagesWatchFailure(err, uncertain))
		out := gateway.MessagesWatchResult{Page: wire.Page{Outcome: outcome}}
		if outcome == wire.OutcomeUnknown {
			out.Reason = messageReplyCause("Wait", err)
		}
		return out
	}
	if !w.current() {
		w.close()
		call, cancel := context.WithTimeout(ctx, messagesWatchBudget)
		err := w.starting(call)
		if err != nil {
			defer cancel()
			if errors.Is(err, errCodexReceivingSuspended) {
				return gateway.MessagesWatchResult{Page: wire.Page{Outcome: wire.OutcomeUnavailable}}, nil
			}
			out := failure("unavailable", err)
			var hello *codexHeadersHelloError
			if out.Outcome == wire.OutcomeUnavailable && errors.As(err, &hello) && call.Err() == nil {
				// Pre-hello runtimes may serve this authenticated read
				// on an ordinary connection. A failed hello never selects
				// that path for the rest of the chat or masks a refusal.
				return w.chat.messagesWatch(call, in)
			}
			return out, nil
		}
		cancel()
	}
	if !w.current() {
		w.close()
		return gateway.MessagesWatchResult{Page: wire.Page{Outcome: wire.OutcomeUnavailable}}, nil
	}
	name := w.chat.contextName
	ordinary := func(revision string, waitMs int64) (wire.Page, error) {
		call, cancel := context.WithTimeout(ctx, messagesWatchBudget)
		defer cancel()
		return w.session.wait(call, name, revision, waitMs)
	}
	seed := w.previous.Revision == ""
	var page wire.Page
	var parked bool
	var err error
	switch {
	case seed:
		page, err = ordinary("", 0)
	case in.WaitMs == codexHeadersLegacyWaitMs && in.Revision == w.previous.Revision:
		page, parked, err = w.session.waitHeaders(ctx, name, w.previous, codexHeadersLegacyWaitMs)
	default:
		page, err = ordinary(in.Revision, in.WaitMs)
	}
	if err == nil && page.Outcome == wire.OutcomeGap && !seed && in.Revision != "" {
		seed = true
		page, err = ordinary("", 0)
	}
	if err != nil {
		out := failure("unknown", err)
		w.close()
		return out, nil
	}
	if !w.current() {
		w.close()
		return gateway.MessagesWatchResult{Page: wire.Page{Outcome: wire.OutcomeUnavailable}}, nil
	}
	if page.Outcome != wire.OutcomePage {
		w.close()
		return gateway.MessagesWatchResult{Page: wire.Page{Outcome: page.Outcome}}, nil
	}
	if !validMessagesWatchPage(page) {
		w.close()
		return gateway.MessagesWatchResult{Page: wire.Page{Outcome: wire.OutcomeInvalid}}, nil
	}
	w.rearm = page.Revision != "" && (seed || parked && page.Revision != w.previous.Revision)
	w.previous = page
	page.Headers = nil
	return gateway.MessagesWatchResult{Page: page, WatchMetadata: gateway.WatchMetadata{Context: name}}, nil
}
