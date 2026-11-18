package agentconn

import (
	"context"
	"encoding/json"
	"fmt"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
	"strconv"
	"strings"
	"time"
)

func (b *messagesBackend) MessagesPrepare(ctx context.Context, in gateway.MessagesPrepareInput) (gateway.MessagesPrepareOutput, error) {
	// A runtime whose names read answered resolves the receiver word from
	// each receiver's own registration; before that the catalogue's
	// receiver words translate it.
	if gateway.ReceiverTooLong(in.Receiver) {
		return gateway.MessagesPrepareOutput{Outcome: "invalid", Guidance: "This receiver name is too long. Send again with receiver app:<name>, using a program from oa_messages_inboxes_list. Nothing was sent."}, nil
	}
	receiver, conversation := gateway.ReceiverName(b, in.Receiver), in.Context
	// A reply-only turn that read from one chat of this program prepares for
	// that chat: its thread (S5 ruling, 2026-11-22).
	sendAs := b.prepareReceiver(receiver)
	if turn := b.turnBackend().replyOnly; turn.Active() {
		// A woken turn resolves the word once and prepares for that name.
		sendAs = gateway.ReceiverResource(b, b.turnReceiver(ctx, receiver))
		if conversation == "" && in.ContextTitle == "" {
			conversation = turn.ThreadContext(sendAs)
		}
	}
	request := wire.PrepareRequest{Receiver: sendAs, Context: conversation, ContextTitle: in.ContextTitle, Subject: in.Subject, Body: in.Body, TTLMs: in.TTLMs, AnswerWithinMs: in.AnswerWithinMs}
	if in.Kind != "" {
		kind, ok := wire.ParseKind(in.Kind)
		if !ok {
			return gateway.MessagesPrepareOutput{Outcome: "invalid", Guidance: "Invalid message kind."}, nil
		}
		request.Kind = &kind
	}
	// A bound chat prepares from its own receiving inbox, as Send carries its
	// return context: the runtime checks this process owns that inbox, and
	// its same-app test reads the chat context.
	sender, ok := b.chatBoundBackend(ctx)
	if !ok {
		return gateway.MessagesPrepareOutput{Outcome: "unavailable", Guidance: "Native message preparation unavailable."}, nil
	}
	c, err := sender.native(ctx)
	if err != nil {
		return gateway.MessagesPrepareOutput{Outcome: "unavailable", Guidance: "Native message preparation unavailable."}, nil
	}
	out, err := c.Prepare(sender.inboxInstance(), sender.contextName, request)
	if err != nil {
		cause := messageReplyCause("Prepare", err)
		if messageVersionSkew(cause) {
			return gateway.MessagesPrepareOutput{Outcome: "unknown", Reason: cause, Guidance: messageVersionSkewGuidance + " Nothing was sent by this operation."}, nil
		}
		return gateway.MessagesPrepareOutput{Outcome: "unknown", Reason: cause, Guidance: messagePrepareLostGuidance(cause)}, nil
	}
	result := gateway.MessagesPrepareOutput{Outcome: out.Outcome.String(), Guidance: out.Reason, Choices: out.Choices}
	// Preserve the established MCP presentation of native reason codes. The
	// native service remains the owner of discovery and selection decisions.
	switch {
	case out.Outcome == wire.OutcomeForbidden && strings.HasPrefix(out.Reason, "access:") && len(out.Reason) > len("access:"):
		result.Reason = out.Reason
		result.Guidance = fmt.Sprintf("Use oa_messages_request_access with receiver %q and a stable idempotency_key. Only the person can allow this direction. If access is pending or unconfirmed, tell the person to ask their agent to continue in the same chat, then end the turn. It will check access again before sending. When the person asks you to continue, use the same receiver and idempotency_key. Prepare and send only after permission is confirmed.", strings.TrimPrefix(out.Reason, "access:"))
	case out.Outcome == wire.OutcomeForbidden:
		result.Reason = out.Reason
		result.Guidance = gateway.MessageForbiddenGuidance(gateway.AgentTitleText(b, request.Receiver), out.Reason)
	case out.Outcome == wire.OutcomeUnavailable && out.Reason == "not_found":
		result.Outcome = "not_found"
		result.Guidance = "No application is registered with this receiver name."
		if titles := gateway.QuotedAgentTitles(b); titles != "" {
			result.Guidance += " Send again with one of these names: " + titles + "."
		}
	case out.Outcome == wire.OutcomeUnavailable && out.Reason == "discovery_incomplete":
		result.Reason = out.Reason
		result.Guidance = "Inbox discovery could not be confirmed; prepare again. Nothing was sent."
	case out.Outcome == wire.OutcomeConflict && out.Reason == "ambiguous_receiver":
		result.Outcome = "ambiguous_receiver"
		if len(out.Choices) == 0 {
			if named := gateway.AgentAppsTitled(b, in.Receiver); len(named) > 1 {
				result.Guidance = "More than one registered application matches this receiver: " + strings.Join(named, ", ") + ". Ask the person which one they meant, then send again with that app's app:<name>. Nothing was sent."
				break
			}
			result.Guidance = "More than one registered application matches this receiver. Read oa_messages_inboxes_list and send again with the program written there. Ask the person which application they meant when needed. Nothing was sent."
			break
		}
		if in.Context == "" && in.ContextTitle == "" {
			result.Guidance = messageProgramChoiceGuidance(receiverText(b, request.Receiver), out.Choices)
			break
		}
		result.Guidance = messagePrepareChoiceGuidance(out.Choices)
	case out.Outcome == wire.OutcomeUnavailable && out.Reason == "no_reachable_chat":
		result.Outcome = "no_reachable_chat"
		program := receiverText(b, request.Receiver)
		result.Guidance = "OpenAbstractions knows no " + program + " chat yet, so nothing was sent. Tell the person to open a " + program + " chat with OpenAbstractions connected once; after that it stays reachable."
	case out.Outcome == wire.OutcomeUnavailable && out.Reason == "receiver_lapsed":
		result.Outcome = "receiver_lapsed"
		result.Guidance = "The receiver's last OpenAbstractions connection stopped renewing without closing: its host ended it or it failed. Tell the person that agent's OA connection failed and needs its MCP server restarted or its chat reopened. Do not guess or ask the person for internal identifiers."
	case out.Outcome == wire.OutcomeUnavailable && out.Reason == "receiver_withdrawn":
		result.Outcome = "receiver_withdrawn"
		result.Guidance = "The receiver's last OpenAbstractions connection closed normally and none is open now. The person can reopen that agent's chat. Do not guess or ask the person for internal identifiers."
	case out.Outcome == wire.OutcomeInvalid && out.Reason == "chat_required":
		result.Outcome, result.Reason = "chat_required", out.Reason
		result.Guidance = messageChatRequiredGuidance(receiverText(b, request.Receiver), out.Choices)
	case out.Outcome == wire.OutcomeInvalid && messagePrepareInvalidSteps[out.Reason] != "":
		result.Reason = out.Reason
		result.Guidance = messagePrepareInvalidSteps[out.Reason]
	case out.Outcome == wire.OutcomeUnavailable && out.Reason == "receiver_unavailable":
		result.Outcome = "receiver_unavailable"
		result.Guidance = "No authorized live inbox for that receiver is visible. Keep OpenAbstractions MCP connected in the intended agent app. After an update or closed connection, use that host's supported MCP restart/reconnect or close and reopen the client, then discover again. Permission alone does not keep an inbox open. Do not guess or ask the person for internal application/context identifiers. Tell the person to open a chat in that app with OpenAbstractions connected, then try again."
	}
	if out.Outcome != wire.OutcomePage || out.SendRequest == nil {
		return result, nil
	}
	var args gateway.MessagesSendInput
	if err := json.Unmarshal(wire.EncodeSendRequest(out.SendRequest), &args); err != nil {
		return gateway.MessagesPrepareOutput{Outcome: "unavailable", Guidance: "Native prepared request unavailable."}, nil
	}
	result.Outcome = "prepared"
	result.SendArguments = &args
	result.ChatTitle, result.Context = out.ChatTitle, args.Context
	result.Next = "Nothing is sent yet. Now call oa_messages_send with send_arguments exactly as returned, every field included."
	result.Expires = time.UnixMilli(args.ExpiresUnixMs).UTC().Format(time.RFC3339Nano)
	result.Guidance = "send_arguments.to and send_arguments.context name the receiver and its chat. Retain send_arguments before passing that exact object to oa_messages_send. Native Send rechecks authority and deadlines. Reconcile uncertain Send with identical original arguments on the same native connection; never prepare again or recompute deadlines."
	return result, nil
}

// messagePrepareInvalidSteps names, for each refusal of the request's own
// fields, the one change that makes Prepare succeed.
var messagePrepareInvalidSteps = map[string]string{
	"lifetime": "Nothing was sent. Set ttl_ms from 1000 to 604800000 and at least as long as answer_within_ms, and leave answer_within_ms out of a note.",
	"kind":     "Nothing was sent. Set kind to question or note, or leave it out.",
	"text":     "Nothing was sent. Give a non-empty plain-text body of at most 8192 bytes and a one-line subject of at most 80 characters.",
	"receiver": "Nothing was sent. Name the receiver as a connected agent's name or app:<name>.",
}

const messageUnclearChoiceGuidance = " If the displayed titles do not identify the intended chat, ask the person to rename it in its app, then discover the choices again. OA connection last-seen times describe connection observations and cannot establish which chat the person used."

// messageProgramChoiceGuidance answers a program-only send that found several
// live chats (architect rulings P3, 2026-11-22, and 2026-11-28 on a receiver
// name with several chats). The sending agent chooses; the hints are shown and
// OA acts on none of them.
// receiverText names a receiver in guidance as gateway.AgentTitleText does,
// or as "that agent app" when the name cannot stand in text.
func receiverText(names gateway.AgentNames, receiver string) string {
	if text := gateway.AgentTitleText(names, receiver); text != "" {
		return text
	}
	return "that agent app"
}

func messageProgramChoiceGuidance(program string, choices []wire.Inbox) string {
	titles := make([]string, 0, len(choices))
	for _, choice := range choices {
		title := "an unnamed chat"
		if choice.ChatTitle != "" {
			title = strconv.Quote(choice.ChatTitle)
		}
		if len(choice.Hints) != 0 {
			title += " (" + strings.Join(choice.Hints, ", ") + ")"
		}
		titles = append(titles, title)
	}
	return "Several " + program + " chats can receive: " + strings.Join(titles, ", ") + ". Nothing was sent. Pick the one this message belongs to from the person's words and these hints, then call oa_messages_send with the same receiver and body plus that choice's context. Ask the person only if you can't choose."
}

// messageChatRequiredGuidance answers a send that named a program and no
// chat: the agent picks the chat.
func messageChatRequiredGuidance(program string, choices []wire.Inbox) string {
	titles := make([]string, 0, len(choices))
	for _, choice := range choices {
		title := "an unnamed chat"
		if choice.ChatTitle != "" {
			title = strconv.Quote(choice.ChatTitle)
		}
		var facts []string
		if state := messageChoiceState(choice); state != "" {
			facts = append(facts, state)
		}
		if choice.LastExchangedUnixMs != 0 {
			facts = append(facts, "last exchanged with you "+time.UnixMilli(choice.LastExchangedUnixMs).UTC().Format("2006-01-02 15:04 UTC"))
		}
		if len(facts) != 0 {
			title += " (" + strings.Join(facts, ", ") + ")"
		}
		titles = append(titles, title)
	}
	return "Nothing was sent. Name the " + program + " chat: " + strings.Join(titles, ", ") + ". Pick the one the person means from your conversation, then call oa_messages_send with the same receiver and body plus that chat's context. If you can't tell, ask the person."
}

// messageChoiceState says whether a choice's chat is open now, how a closed
// chat gets the message, or what keeps OA from waking it. A choice without
// reach states nothing.
func messageChoiceState(choice wire.Inbox) string {
	if choice.Reach != nil && *choice.Reach == wire.InboxReachOpen {
		return "open now"
	}
	if choice.WakeBlocked != nil {
		switch *choice.WakeBlocked {
		case wire.WakeBlockedHelperUnsigned:
			return "closed; OA can't wake it because its connector isn't signed"
		case wire.WakeBlockedHelperOtherPublisher:
			return "closed; OA can't wake it because another publisher signed its connector"
		case wire.WakeBlockedHelperMissing:
			return "closed; OA can't wake it because its connector is missing"
		case wire.WakeBlockedWakeUnsupported:
			return "closed; its app can't start a turn, so it reads the message when someone next uses it"
		case wire.WakeBlockedAppClosed, wire.WakeBlockedHopLimit:
			return "closed; it reads the message when its app is opened"
		}
		return "closed; OA couldn't wake it, so it reads the message when someone next uses it"
	}
	if choice.Reach == nil {
		return ""
	}
	switch *choice.Reach {
	case wire.InboxReachQueued:
		return "closed; it reads the message when it opens"
	case wire.InboxReachStartsOnQuestion:
		return "closed; a question starts it"
	}
	return ""
}

// The native listing gives each chat that shares a host title a distinct
// title, so the choices name themselves for the model and the person.
func messagePrepareChoiceGuidance(choices []wire.Inbox) string {
	titles := make([]string, 0, len(choices))
	for _, choice := range choices {
		if choice.ChatTitle == "" {
			titles = append(titles, "an unnamed chat")
			continue
		}
		titles = append(titles, strconv.Quote(choice.ChatTitle))
	}
	lead := "More than one authorized chat matches: "
	if len(choices) == 1 {
		// A name that can pass to another chat is confirmed before sending.
		lead = "This chat matches, but its name can pass to another chat: "
	}
	guidance := lead + strings.Join(titles, ", ") + ". Call oa_messages_prepare again with the chosen choice's context as context, or ask the person which chat they mean when the titles do not decide it; keep the context out of the conversation."
	return guidance + messageUnclearChoiceGuidance
}
