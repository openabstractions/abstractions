package main

import (
	"errors"
	"strings"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// Preserve the authority owner's observed decision; an outage supplies no
// denied/not-granted conclusion and carries no invented refusal detail.
func messageRightsRefusal(decision rights.Decision) *rights.RefusalDetail {
	detail := &rights.RefusalDetail{Source: rights.RefusalSourceRights, Action: ActionApplicationMessage}
	switch decision.Outcome {
	case rights.DecisionOutcomeDenied:
		detail.Decision, detail.Ask = rights.RefusalDecisionDenied, rights.RefusalAskNone
	case rights.DecisionOutcomeNotGranted:
		detail.Decision, detail.Ask = rights.RefusalDecisionNotGranted, rights.RefusalAskAvailable
	default:
		return nil
	}
	return detail
}

// Acceptance identity stays immutable. Observation flags come from the
// original canonical acceptance, including for an independently keyed alias.
// This performs no admission, first-use question, queue write or budget charge.
func (r *messagesReceiver) projectSendReceipt(result msg.SendResult) msg.SendResult {
	if result.Outcome != msg.OutcomeSent {
		return result
	}
	store := r.host.messages
	original, key, err := store.readByID(r.ctx, result.MessageID)
	if err != nil || original == nil {
		// The message is stored: the answer stays sent with its id, and only
		// what the read would have added is left out.
		result.ReceiverWatching = false
		r.reportMessageError("receipt projection", errors.New("canonical acceptance observation unavailable"))
		return result
	}
	if err = r.host.flushMessageAudit(r.ctx, key, original.Token); err != nil {
		r.reportMessageError("audit append pending", err)
	}
	if original.Lost {
		result.ReceiverWatching = false
		if original.Actor.Remote != nil {
			result.Refused = original.Refused
		}
		return result
	}
	state, permitted, err := r.host.reconcileMessageState(r.ctx, key, original)
	currentPermit := permitted && err == nil
	if err != nil {
		// A quiet canonical state read still reports the service's confirmed hold
		// while its external eligibility/permission source is unavailable.
		state, err = store.currentState(r.ctx, key, original)
		if err != nil {
			result.ReceiverWatching = false
			return result
		}
	}
	request, err := decodeRetainedMessageRequest(original.Spec)
	if err != nil {
		result.Outcome = msg.OutcomeUnknown
		result.ReceiverWatching = false
		return result
	}
	result.AwaitingPermission = state.Held && !state.Refused
	if original.Actor.Remote != nil {
		result.Refused = state.Refused
	}
	// A marker that does not read keeps the stricter launcher rule.
	launcherTarget, err := store.recordToLauncherChat(r.ctx, key, original, request)
	if err != nil {
		launcherTarget = true
	}
	canObserve := !launcherTarget || currentPermit && !state.Held && !state.Refused
	if launcherTarget && canObserve && original.Actor.Remote == nil {
		sameApp := original.Actor.Application == strings.TrimPrefix(request.To, "app:")
		if !sameApp {
			sameApp, err = store.inboxProgramCounts(r.ctx, original.Actor.Account, original.Receiver, request.Context, original.Actor.Program)
			if err != nil {
				result.ReceiverWatching = false
				return result
			}
		}
		if sameApp {
			canObserve, err = r.host.messageSameAppInProject(r.ctx, original.Actor, original.Receiver, request.Context)
			if err != nil {
				result.ReceiverWatching = false
				return result
			}
		}
	}
	// Every known, unretired chat sees the message at its next turn, so
	// messages@1 answers receiver_watching true for it. reason says when no inbox of that chat is live, so
	// the sender learns nothing will wake it now. An old receipt exposes its
	// own acceptance; current boxed destination details still require the
	// caller's affirmative current routing permission.
	result.ReceiverWatching = canObserve
	notLive := ""
	if canObserve && r.host.directory != nil && request.Withdraw == "" {
		if live, why := r.host.directory.messageReceiverLive(r.ctx, strings.TrimPrefix(request.To, "app:"), request.Context); !live {
			notLive = why
		}
	}
	if result.Reason == "" && launcherTarget && canObserve && original.Actor.Remote == nil && request.Withdraw == "" && r.host.directory != nil {
		if open, err := r.host.directory.messageContextOpen(r.ctx, strings.TrimPrefix(request.To, "app:"), request.Context); err == nil && !open {
			if row, err := store.launcherDeliveryTarget(r.ctx, original.Actor.Account, original.Receiver, request.Context); err == nil && row.Box != "" {
				result.Reason, result.ChatTitle = "receiver_closed", row.Title
			}
		}
	}
	if result.Reason == "" {
		result.Reason = notLive
	}
	// A chat OA cannot wake now is not watching; wake_blocked says why. A
	// held or refused send learns nothing about the receiving chat.
	if canObserve && !state.Held && !state.Refused && original.Actor.Remote == nil && request.Withdraw == "" {
		receiving := messageStateReceiver(original, request)
		result.WakeBlocked = store.chatWakeBlocked(r.ctx, receiving.Account, receiving.Program, receiving.Context)
		if result.WakeBlocked == nil {
			result.WakeBlocked = r.host.workNotAllowed(r.ctx, original.Actor, receiving)
		}
		if r.host.directory != nil {
			result.ReceiverActivity = r.host.directory.chatActivities.of("app:"+receiving.Application, receiving.Context)
		}
		if result.WakeBlocked != nil {
			result.ReceiverWatching = false
		}
		// The chat's last wake started no turn: the message waits for the
		// chat until a later wake is accepted.
		if result.WakeBlocked == nil && store.chatNotStarted(r.ctx, receiving.Account, receiving.Program, receiving.Context) {
			result.Reason, result.ReceiverWatching = "receiver_closed", false
		}
	}
	// A paired computer's sender reads work_not_allowed in the answer this
	// runtime returns through the peer, and nothing else about the receiving
	// chat.
	if canObserve && !state.Held && !state.Refused && original.Actor.Remote != nil && request.Withdraw == "" {
		if blocked := r.host.workNotAllowed(r.ctx, original.Actor, messageStateReceiver(original, request)); blocked != nil {
			result.WakeBlocked, result.ReceiverWatching = blocked, false
		}
	}
	// A local sent result names the chat it reached (architect ruling
	// 2026-11-12, (a)); a retry reads the same original request.
	if original.Actor.Remote == nil && original.Forward == nil && request.Withdraw == "" {
		result.Context = request.Context
		if result.ChatTitle == "" && canObserve && !state.Held && !state.Refused {
			result.ChatTitle = r.messageChatTitle(request.To, request.Context)
		}
	}
	return result
}
