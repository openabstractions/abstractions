package main

import (
	"context"
	"encoding/json"
	"log"
	"strings"

	cas "github.com/openabstractions/abstraction-cas/go"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstraction-facade/go/grants"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// A sender asks for urgency with InterruptTurn on a message it already sent.
// The message itself is an ordinary one in every case. When the person
// turned on the sending program's rule application.message_interrupt on
// app:<receiver>, the receiving app declares stops_turn and its chat states a
// running turn, the runtime writes one interrupt record of the messages
// service into the receiving chat's inbox. The receiving integration reads
// it from its inbox watch and stops the turn through its program's own stop.
// The record grants nothing and wakes nothing.
const (
	serviceEventStateInterrupt = "interrupt"
	// messageUrgentNotAllowed is the reason of an interrupt whose sender
	// holds no interrupt rule for the receiver.
	messageUrgentNotAllowed = "urgent_not_allowed"
)

// interruptStops reports whether the receiving app declares stops_turn.
// Tests replace it.
var interruptStops = func(ctx context.Context, d *applicationDirectory, application string) bool {
	return d.declaresStopsTurn(ctx, application)
}

// InterruptTurn asks the receiving chat of a message this inbox sent to end
// its running turn.
func (r *messagesReceiver) InterruptTurn(instance, sourceContext, messageID string) (msg.StopResult, error) {
	if r.remote != nil || r.call == nil || r.selectedPeer != "" {
		return msg.StopResult{Outcome: msg.OutcomeForbidden}, nil
	}
	if r.host == nil || r.host.directory == nil || r.host.messages == nil || r.host.messageRights == nil {
		return msg.StopResult{Outcome: msg.OutcomeUnavailable}, nil
	}
	actor, subject, _, ok := r.owner(instance, sourceContext)
	if !ok {
		return msg.StopResult{Outcome: msg.OutcomeForbidden}, nil
	}
	store := r.host.messages
	record, key, err := store.readByID(r.ctx, messageID)
	if err != nil {
		return msg.StopResult{Outcome: msg.OutcomeUnavailable}, nil
	}
	if record == nil || record.Control || record.Actor.Account != actor.Account || record.Actor.Program != actor.Program || record.Actor.Context != sourceContext {
		return msg.StopResult{Outcome: msg.OutcomeUnknown}, nil
	}
	original, err := decodeRetainedMessageRequest(record.Spec)
	if err != nil {
		return msg.StopResult{Outcome: msg.OutcomeUnavailable}, nil
	}
	receiver, _ := strings.CutPrefix(original.To, "app:")
	if r.host.messageRights.decide(r.ctx, subject, grants.ApplicationMessageInterruptAction, original.To).Outcome != rwire.DecisionOutcomePermitted {
		log.Printf("messages: urgent message %s from %s to %s chat %s is an ordinary one: the person has not turned on interrupting for this pair", messageID, actor.Application, receiver, original.Context)
		return msg.StopResult{Outcome: msg.OutcomeForbidden, Reason: messageUrgentNotAllowed}, nil
	}
	state, err := store.currentState(r.ctx, key, record)
	if err != nil {
		return msg.StopResult{Outcome: msg.OutcomeUnavailable}, nil
	}
	if state.Interrupted {
		return msg.StopResult{Outcome: msg.OutcomePage}, nil
	}
	conflict := func(reason string) (msg.StopResult, error) {
		log.Printf("messages: urgent message %s from %s to %s chat %s is an ordinary one: %s", messageID, actor.Application, receiver, original.Context, reason)
		return msg.StopResult{Outcome: msg.OutcomeConflict, Reason: reason}, nil
	}
	// A message its sender withdrew stops nothing, like one that was refused.
	if record.Refused || state.Refused || messageTerminal(state.TaskState) || record.Lost || record.Delivery != nil && record.Delivery.State != msg.DeliveryDelivered {
		return msg.StopResult{Outcome: msg.OutcomeUnknown}, nil
	}
	switch {
	case state.Held:
		return conflict("held")
	case record.Forward != nil || original.PeerKey != "":
		return conflict("paired_computer")
	case record.Acked:
		return conflict("read")
	case !interruptStops(r.ctx, r.host.directory, receiver):
		return conflict("no_stop")
	}
	if activity := r.host.directory.chatActivities.of(original.To, original.Context); activity == nil || *activity != msg.ChatActivityBusy {
		return conflict("not_busy")
	}
	first, err := store.markInterrupted(r.ctx, key, record, true)
	if err != nil {
		r.reportMessageError("urgent interrupt mark", err)
		return msg.StopResult{Outcome: msg.OutcomeUnavailable}, nil
	}
	if !first {
		return msg.StopResult{Outcome: msg.OutcomePage}, nil
	}
	chat := messageActor{Account: actor.Account, Program: record.Receiver, Application: receiver, Context: original.Context}
	if err := store.publishServiceEvent(r.ctx, chat, "app:"+actor.Application, msg.ServiceEvent{Service: serviceEventMessages, Subject: record.ID, State: serviceEventStateInterrupt}); err != nil {
		if _, e := store.markInterrupted(r.ctx, key, record, false); e != nil {
			r.reportMessageError("urgent interrupt mark", e)
		}
		r.reportMessageError("urgent interrupt", err)
		return msg.StopResult{Outcome: msg.OutcomeUnavailable}, nil
	}
	log.Printf("messages: urgent message %s from %s asks %s chat %s to end its running turn", messageID, actor.Application, receiver, original.Context)
	return msg.StopResult{Outcome: msg.OutcomePage}, nil
}

// markInterrupted sets or clears the interrupt mark in the message's state
// file. changed reports whether the mark moved.
func (s *messageStore) markInterrupted(ctx context.Context, key string, record *messageRecord, on bool) (changed bool, err error) {
	err = cas.ChangeLimitContext(ctx, s.statePath(key, record.Token), messageStateLimit, func(raw []byte) ([]byte, error) {
		changed = false
		state, err := readMessageState(raw, record)
		if err != nil {
			return nil, err
		}
		if state.Interrupted == on {
			return raw, nil
		}
		state.Interrupted, changed = on, true
		return json.Marshal(state)
	})
	return changed, err
}
