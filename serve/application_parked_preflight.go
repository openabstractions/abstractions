package main

import (
	"context"
	"errors"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go-core/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstraction-identity/listen"
	rights "github.com/openabstractions/abstraction-rights/go"
	watch "github.com/openabstractions/abstraction-watch/go"
)

type parkedApplicationDispatcher interface {
	ExchangeParkedFrame([]byte, func(*int64) (context.Context, context.CancelFunc, error)) ([]byte, error)
}

var errApplicationsParkedCapacity = errors.New("applications: parked wait capacity reached")

func (h *applicationsHost) parkedApplicationDispatcher(contract string, call *listen.FramedCall) (parkedApplicationDispatcher, error) {
	switch contract {
	case "abstraction.facade/applications@2":
		return &wire.ApplicationsDispatcher{HandlerFor: func(ctx context.Context) wire.Applications {
			return &applicationsReceiver{host: h, call: call, ctx: ctx}
		}}, nil
	case "abstraction.facade/applications@3":
		if h.v3 == nil {
			return nil, wire.DispatchError("unknown_service")
		}
		return &applications.ApplicationsDispatcher{HandlerFor: func(ctx context.Context) applications.Applications {
			return &applicationV3Receiver{host: h, call: call, ctx: ctx}
		}}, nil
	case "abstraction.facade/messages@1":
		if h.messages == nil {
			return nil, wire.DispatchError("unknown_service")
		}
		return &msg.MessagesDispatcher{HandlerFor: func(ctx context.Context) msg.Messages {
			return &messagesReceiver{host: h, call: call, ctx: ctx}
		}}, nil
	default:
		return nil, wire.DispatchError("unknown_field")
	}
}

// A generated dispatcher invokes this bridge only after validating its full
// typed request. Listen alone admits the negotiated native kept call.
func (h *applicationsHost) exchangeParkedApplicationFrame(call *listen.FramedCall, contract, method string, parkedSlots chan struct{}) error {
	dispatcher, err := h.parkedApplicationDispatcher(contract, call)
	if err != nil {
		return err
	}
	setupReceive := contract == "abstraction.facade/applications@3" && method == "ReceiveSetupRequest"
	observation := setupReceive || contract == "abstraction.facade/applications@2" && method == "Observe" ||
		contract == "abstraction.facade/applications@3" && (method == "Observe" || method == "ObserveOwn" || method == "ObserveLocalHost")
	admit := call.AdmitParkedWait
	if observation {
		admit = call.AdmitParkedObservation
	}
	reserved := false
	defer func() {
		if reserved {
			<-parkedSlots
		}
	}()
	reply, err := dispatcher.ExchangeParkedFrame(call.Frame, func(timeoutMs *int64) (context.Context, context.CancelFunc, error) {
		select {
		case parkedSlots <- struct{}{}:
			reserved = true
		default:
			return nil, nil, errApplicationsParkedCapacity
		}
		deadline, err := admit(h.ctx, timeoutMs, applicationsCallBudget)
		if err != nil {
			return nil, nil, err
		}
		waiting := call.WaitContext()
		var ctx context.Context
		var cancel context.CancelFunc
		if deadline.IsZero() {
			ctx, cancel = context.WithCancel(waiting)
		} else {
			ctx, cancel = context.WithDeadline(waiting, deadline)
		}
		if err := ctx.Err(); err != nil {
			cancel()
			return nil, nil, err
		}
		peer, err := call.Peer()
		if err != nil {
			cancel()
			return nil, nil, err
		}
		ctx = context.WithValue(rights.WithBoundPeer(ctx, peer), hostLifetimeKey{}, h.ctx)
		if observation && h.registrationRights != nil && h.registrationRights.policy != nil {
			// Rights publishes both commits and real grant expiry. Subscribe
			// before taking the observer's first snapshot.
			var advance func()
			switch {
			case setupReceive:
				advance = h.setup.changeGate().Advance
			case method == "Observe":
				advance = h.directory.gate.Advance
			}
			if advance != nil {
				remove := h.registrationRights.policy.OnChange(advance)
				end := cancel
				cancel = func() { end(); remove() }
			}
		}
		return watch.WithParkedWait(ctx, time.Time{}), cancel, nil
	})
	if err != nil {
		return err
	}
	return replyLogged(call.WaitContext(), call, reply)
}
