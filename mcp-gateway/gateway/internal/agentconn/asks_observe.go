package agentconn

import (
	"context"
	"errors"
	"fmt"

	waitwire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/responderwait"
	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

const asksObserveMaxMs = 30000 // ResponderWait.Observe on a kept session.

var errAsksObserveLegacy = errors.New("delegated Asks Observe unavailable on this runtime version")

type responderObserveSession interface {
	ExchangeFrameContext(context.Context, []byte) ([]byte, error)
	ExchangeFrameParkedContext(context.Context, []byte, func(int64) ([]byte, error), func(*int64) ([]byte, error)) ([]byte, bool, error)
	Close() error
}

// The ResponderWait generated constructor accepts the normal exchange
// interface. Keep both that exchange and its parked extension on this
// verified session under the explicit owner of each operation.
type responderObserveTransport struct {
	responderObserveSession
	ctx    context.Context
	parked bool
}

func (t *responderObserveTransport) ExchangeFrame(frame []byte) ([]byte, error) {
	return t.ExchangeFrameContext(t.ctx, frame)
}

// ExchangeFrameTimed carries the caller's remaining time to a server that
// reads timeout_ms, when the session can.
func (t *responderObserveTransport) ExchangeFrameTimed(frame []byte, timed func(int64) ([]byte, error)) ([]byte, error) {
	if s, ok := t.responderObserveSession.(interface {
		ExchangeFrameTimedContext(context.Context, []byte, func(int64) ([]byte, error)) ([]byte, error)
	}); ok {
		return s.ExchangeFrameTimedContext(t.ctx, frame, timed)
	}
	return t.ExchangeFrameContext(t.ctx, frame)
}

func (t *responderObserveTransport) ExchangeFrameParkedContext(ctx context.Context, frame []byte,
	timed func(int64) ([]byte, error), park func(*int64) ([]byte, error),
) ([]byte, bool, error) {
	return t.responderObserveSession.ExchangeFrameParkedContext(ctx, frame, timed, func(budget *int64) ([]byte, error) {
		out, err := park(budget)
		t.parked = err == nil
		return out, err
	})
}

// asksObserver keeps a separate session from Messages. One active
// exchange owns each FrameSession, including while its read is parked.
type asksObserver struct {
	session responderObserveSession
	owner   context.Context
	stop    context.CancelFunc
	cursor  string
}

func openNativeAsksObserver(setup, lifetime context.Context, machine *client.Machine) (*asksObserver, error) {
	binding, err := machine.ResolveService(setup, client.AsksResponderWaitContract, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		return nil, err
	}
	transport := binding.Transport().WithDefaults(0, 1<<20)
	// A runtime with Observe but without the parked bit re-arms its ordinary
	// 30s wire wait inside the existing wake observation operation budget.
	transport.Timeout = messagesWatchBudget
	owner, stop := context.WithCancel(lifetime)
	stopOpening := context.AfterFunc(setup, stop)
	session, err := transport.OpenSession(owner)
	if err != nil {
		stopOpening()
		stop()
		return nil, errors.Join(err, setup.Err())
	}
	observer := &asksObserver{session: session, owner: owner, stop: stop}
	observer.cursor, err = observer.seed(setup)
	if !stopOpening() || setup.Err() != nil || owner.Err() != nil {
		err = errors.Join(err, setup.Err(), owner.Err())
	}
	if err != nil {
		closeErr := observer.Close()
		if olderResponderObserve(err) && closeErr == nil {
			return nil, errAsksObserveLegacy
		}
		return nil, errors.Join(err, closeErr)
	}
	return observer, nil
}

func (o *asksObserver) Close() error {
	defer o.stop()
	return o.session.Close()
}

func (o *asksObserver) observe(ctx context.Context, cursor string, waitMs int64) (waitwire.WaitingChange, bool, error) {
	transport := &responderObserveTransport{responderObserveSession: o.session, ctx: ctx}
	value, err := waitwire.NewResponderWaitClient(transport).WithContext(ctx).Observe(cursor, waitMs)
	return value, transport.parked, err
}

func (o *asksObserver) seed(ctx context.Context) (string, error) {
	page, _, err := o.observe(ctx, "", 0)
	if err != nil {
		return "", err
	}
	if page.Outcome != waitwire.OutcomePage || page.Next == "" {
		return "", fmt.Errorf("delegated Asks Observe seed: %s", page.Outcome)
	}
	return page.Next, nil
}

func olderResponderObserve(err error) bool {
	// Only the typed reply to this verified exchange proves an old
	// endpoint. Transport errors and joined trust failures stay errors.
	refused, ok := err.(*waitwire.ServiceError)
	return ok && refused.Code == waitwire.ServiceErrorCodeUnknownMethod
}

func (o *asksObserver) follow(onChange func(context.Context, *waitwire.WaitingPage)) error {
	for o.owner.Err() == nil {
		change, parked, err := o.observe(o.owner, o.cursor, asksObserveMaxMs)
		if err != nil {
			return err
		}
		if err := o.owner.Err(); err != nil {
			return err
		}
		if change.Outcome != waitwire.OutcomePage && change.Outcome != waitwire.OutcomeGap {
			return fmt.Errorf("delegated Asks Observe: %s", change.Outcome)
		}
		if change.Outcome == waitwire.OutcomePage && change.Next == o.cursor {
			if parked {
				// With no caller cutoff the parked call had no wait end.
				return errors.New("delegated Asks Observe returned an unchanged parked cursor")
			}
			continue
		}
		if err := o.confirmChange(change, onChange); err != nil {
			return err
		}
	}
	return o.owner.Err()
}

func (o *asksObserver) confirmChange(change waitwire.WaitingChange, onChange func(context.Context, *waitwire.WaitingPage)) error {
	call, cancel := context.WithTimeout(o.owner, messagesWatchBudget)
	defer cancel()
	cursor := change.Next
	if change.Outcome == waitwire.OutcomeGap {
		var err error
		cursor, err = o.seed(call)
		if err != nil {
			return err
		}
	}
	if cursor == "" {
		return errors.New("delegated Asks Observe returned an empty change cursor")
	}
	transport := &responderObserveTransport{responderObserveSession: o.session, ctx: call}
	page, err := waitwire.NewResponderWaitClient(transport).WithContext(call).ListWaiting("", 64)
	if err != nil {
		return err
	}
	if err := call.Err(); err != nil {
		return err
	}
	o.cursor = cursor
	onChange(call, &page)
	return call.Err()
}

// relayAsksChanges reads the existing authorized wake snapshot
// after the runtime signals a delegated list change. The relay sends only
// a hint tied to this exact private helper occurrence.
func (b *messagesBackend) relayAsksChanges(o *asksObserver, s *agentStdio, watch *headersWatch) error {
	return o.follow(func(call context.Context, waiting *waitwire.WaitingPage) {
		var meta gateway.WatchMetadata
		if !b.readAsksWakeFrom(call, &meta, waiting) {
			return
		}
		s.LockOutput()
		defer s.UnlockOutput()
		if s.headersWatch == watch && call.Err() == nil {
			writeHeadersHint(s.HostOut(), watch.key, "changed")
		}
	})
}
