package main

import (
	"context"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"log"
	"strings"
	"time"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	watch "github.com/openabstractions/abstraction-watch/go"
)

// messagesReceiver shares the Applications native listener. All actor facts
// come from its retained call and the existing kept-image owner.
type messagesReceiver struct {
	host                             *applicationsHost
	call                             *listen.FramedCall
	ctx                              context.Context
	remote                           *messageRemoteCall
	selectedPeer, selectedGeneration string
}

// finishing is a copy of r for the rest of a call whose durable change has
// started: its ctx is durableFinish's.
func (r *messagesReceiver) finishing() (*messagesReceiver, context.CancelFunc) {
	ctx, cancel := durableFinish(r.ctx)
	c := *r
	c.ctx = ctx
	return &c, cancel
}

func (r *messagesReceiver) reportMessageError(stage string, err error) {
	if r.host.report != nil {
		r.host.report(fmt.Errorf("messages: %s: %w", stage, err))
	}
}

func (r *messagesReceiver) InboxOpen(instance, contextName, status string) (msg.InboxChange, error) {
	defer r.host.reportSlowPresence("inbox open", time.Now())
	v := r.host.directory.openNativeInbox(r.ctx, r.call, instance, contextName, status, r.host.messages)
	r.host.reportUnreadCaller("inbox open", v.cause)
	return r.inboxChange(v)
}

// DescribeMetadata names the optional trailing arguments this runtime reads.
func (*messagesReceiver) DescribeMetadata() ([]string, map[string]string) {
	return nil, map[string]string{"LoopsForPerson.cursor": "true", "InboxOpenChat.predecessor": "true", "TurnWake.blocked": "true"}
}

func (r *messagesReceiver) InboxOpenChat(instance, sourceContext, status string, binding msg.ChatBinding) (msg.ChatInboxChange, error) {
	return r.InboxOpenChatWithPredecessor(instance, sourceContext, status, binding, nil)
}

func (r *messagesReceiver) InboxOpenChatWithPredecessor(instance, sourceContext, status string, binding msg.ChatBinding, predecessor *string) (msg.ChatInboxChange, error) {
	if r.remote != nil || r.call == nil {
		return msg.ChatInboxChange{Outcome: msg.OutcomeForbidden}, nil
	}
	defer r.host.reportSlowPresence("chat inbox open", time.Now())
	var continued string
	if predecessor != nil {
		continued = *predecessor
	}
	v := r.host.directory.openNativeInboxClaim(r.ctx, r.call, instance, sourceContext, status, &binding, continued, r.host.messages)
	r.host.reportUnreadCaller("chat inbox open", v.cause)
	if v.checkpoint != nil {
		// Outside the directory lock. Last-seen is display data: a failed
		// checkpoint keeps the older copy and writes a log line.
		if err := v.checkpoint(); err != nil {
			r.reportMessageError("chat last-seen checkpoint", fmt.Errorf("%T (canceled=%t deadline=%t)", err, errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded)))
		}
	}
	change, err := r.inboxChange(v)
	return msg.ChatInboxChange{Outcome: change.Outcome, Context: v.context, Revision: change.Revision, Holder: change.Holder, OpenedUnixMs: change.OpenedUnixMs, Reason: change.Reason}, err
}

// nativeInboxCauseName names a refused inbox open's cause for the log: the
// runtime's own fixed inbox errors by their text, which holds no private
// data, and any other cause by its type alone.
func nativeInboxCauseName(cause error) string {
	for _, known := range []error{errNativeInboxEvidenceExpired, errNativeInboxEnrollmentDeferred, errNativeInboxSourceRetired, errNativeInboxChatsMoving, errNativeInboxClaimRetired, errAgentImageFollowing, errAgentEnrollmentMoving} {
		if errors.Is(cause, known) {
			return known.Error()
		}
	}
	return fmt.Sprintf("%T", cause)
}

func (r *messagesReceiver) inboxChange(v nativeInboxView) (msg.InboxChange, error) {
	// A caller that left before its inbox opened chose to; that is no fault.
	if v.cause != nil && !(errors.Is(v.cause, context.Canceled) && r.ctx.Err() != nil) {
		// Keep the wire refusal unchanged. The existing diagnostic path records
		// only the error type and cancellation class, never context/status text.
		r.reportMessageError("inbox open", fmt.Errorf("%s (canceled=%t deadline=%t)", nativeInboxCauseName(v.cause), errors.Is(v.cause, context.Canceled), errors.Is(v.cause, context.DeadlineExceeded)))
	}
	outcomes := map[string]msg.Outcome{"opened": msg.OutcomeOpened, "held": msg.OutcomeHeld, "forbidden": msg.OutcomeForbidden, "invalid": msg.OutcomeInvalid, "unavailable": msg.OutcomeUnavailable, "ended": msg.OutcomeEnded}
	outcome, ok := outcomes[v.outcome]
	if v.outcome == "page" {
		outcome, ok = msg.OutcomePage, true
	}
	if !ok {
		outcome = msg.OutcomeUnavailable
	}
	var openedAt int64
	if !v.opened.IsZero() {
		openedAt = v.opened.UnixMilli()
	}
	reason := inboxReason(outcome, v)
	if v.outcome == "forbidden" || v.outcome == "ended" {
		var peer *identity.Peer
		if r.call != nil {
			peer, _ = r.call.Peer()
		}
		logPresenceRefusal("inbox_open", v.context, peer, v.outcome, v.rule, reason, v.cause)
	}
	return msg.InboxChange{Outcome: outcome, Revision: v.revision, Holder: v.holder, OpenedUnixMs: openedAt, Reason: reason}, nil
}

// inboxReason is the reason word of a forbidden or unavailable inbox answer:
// the view's own word, a refused caller's word, or the caller fact the
// runtime could not read. Every other answer and cause carries none.
func inboxReason(outcome msg.Outcome, v nativeInboxView) string {
	switch outcome {
	case msg.OutcomeForbidden:
		if v.reason != "" {
			return v.reason
		}
		var refusal *presenceCallerRefusal
		if errors.As(v.cause, &refusal) {
			return refusal.reason
		}
	case msg.OutcomeUnavailable:
		var unread *presenceCallerUnread
		if errors.As(v.cause, &unread) {
			return "unread:" + strings.ReplaceAll(unread.fact, " ", "_")
		}
	}
	return ""
}

func (r *messagesReceiver) InboxesList(query msg.InboxQuery) (result msg.InboxPage, err error) {
	defer func() { r.recordMessageDiscovery("inboxes_list", result.Outcome, result.Reason) }()
	if r.selectedPeer != "" {
		if query.PeerKey != "" && query.PeerKey != r.selectedPeer {
			return messageEmptyInboxes(msg.OutcomeForbidden), nil
		}
		query.PeerKey = r.selectedPeer
	}
	if r.remote != nil {
		return r.remoteInboxes(query), nil
	}
	if query.PairingEpoch != "" {
		return messageEmptyInboxes(msg.OutcomeForbidden), nil
	}
	if query.PeerKey != "" {
		return r.pairedInboxes(query), nil
	}
	if query.Receiver != "" {
		if _, valid := messageApplicationResource(query.Receiver); !valid {
			return messageEmptyInboxes(msg.OutcomeInvalid), nil
		}
		return r.disclosedInboxes(r.inboxesListOf(query.Cursor, query.Receiver)), nil
	}
	return r.disclosedInboxes(r.inboxesList(query.Cursor)), nil
}

func (r *messagesReceiver) AgentApplicationsList() (msg.AgentApplications, error) {
	if r.remote != nil || r.selectedPeer != "" {
		return msg.AgentApplications{Outcome: msg.OutcomeForbidden, AgentApplications: []msg.AgentApplication{}}, nil
	}
	return r.agentApplicationsRead(), nil
}

func (r *messagesReceiver) owner(instance, contextName string) (messageActor, rights.Subject, applicationAgentAdmission, bool) {
	actor, subject, admission, _, ok := r.ownerProcess(instance, contextName)
	return actor, subject, admission, ok
}

// ownerProcess is owner with the owner's receiving process, as a delivery
// owner names it.
func (r *messagesReceiver) ownerProcess(instance, contextName string) (messageActor, rights.Subject, applicationAgentAdmission, string, bool) {
	var actor messageActor
	var subject rights.Subject
	var admission applicationAgentAdmission
	var process string
	ok, err := r.host.directory.withNativeMessageOwnerInfo(r.ctx, r.call, instance, contextName, nil, &admission, func(row *nativeInbox) error {
		subject = row.subject
		actor = messageActor{Account: row.subject.Account, Program: admission.Image.Program, Application: row.application, Context: contextName, ObservedProgram: row.subject.Program}
		process = messageOwnerProcess(row.process)
		return nil
	})
	return actor, subject, admission, process, ok && err == nil && actor.Program != ""
}

func (r *messagesReceiver) Send(instance, sourceContext string, request msg.SendRequest) (msg.SendResult, error) {
	return r.send(instance, sourceContext, request, nil)
}

func (r *messagesReceiver) SendChat(instance, sourceContext string, request msg.ChatSendRequest) (msg.SendResult, error) {
	if r.remote != nil || !applicationContextName.MatchString(request.ReturnContext) {
		return msg.SendResult{Outcome: msg.OutcomeForbidden}, nil
	}
	if result, handled := r.warmChatNote(instance, sourceContext, request); handled {
		return result, nil
	}
	chat := &messageChatRoute{SourceInstance: instance, ReturnContext: request.ReturnContext}
	owned, err := r.host.directory.withNativeInboxOwner(r.ctx, r.call, instance, sourceContext, func(row *nativeInbox) error {
		if row.admission == nil {
			return errors.New("messages: native source admission missing")
		}
		if !row.process.StartTime.IsZero() || row.process.Generation != 0 {
			chat.SourceProcess = messageSourceProcess(row, sourceContext)
		}
		return nil
	})
	if err != nil {
		messageRefused("send", "chat_source", msg.OutcomeUnavailable, err)
		return msg.SendResult{Outcome: msg.OutcomeUnavailable}, nil
	}
	if !owned {
		return msg.SendResult{Outcome: msg.OutcomeForbidden}, nil
	}
	return r.send(instance, sourceContext, request.Request, chat)
}

func messageSourceProcess(row *nativeInbox, sourceContext string) string {
	return messageDigest(fmt.Sprintf("%s\x00%s\x00%d\x00%s\x00%d\x00%s", row.admission.Image.Program, row.admission.Image.Key, row.process.PID, row.process.StartTime.UTC().Format(time.RFC3339Nano), row.process.Generation, sourceContext))
}

func (r *messagesReceiver) send(instance, sourceContext string, request msg.SendRequest, chat *messageChatRoute) (msg.SendResult, error) {
	if r.selectedPeer != "" {
		if request.PeerKey != "" && request.PeerKey != r.selectedPeer {
			return msg.SendResult{Outcome: msg.OutcomeForbidden}, nil
		}
		request.PeerKey = r.selectedPeer
	}
	if r.remote != nil {
		return r.receiveRemoteMessage(instance, sourceContext, request), nil
	}
	if request.PeerKey != "" && (request.Withdraw != "" || request.WithdrawReference != nil) {
		return unsupportedRemoteWithdrawal(), nil
	}
	if request.Origin != nil || request.PairingEpoch != "" {
		return msg.SendResult{Outcome: msg.OutcomeForbidden}, nil
	}
	if request.PeerKey != "" {
		if chat != nil {
			return r.sendPairedMessageWithChat(instance, sourceContext, request, false, false, chat), nil
		}
		return r.sendPairedMessage(instance, sourceContext, request), nil
	}
	if request.ReplyReference != nil || request.WithdrawReference != nil {
		return msg.SendResult{Outcome: msg.OutcomeInvalid}, nil
	}
	result := msg.SendResult{Outcome: msg.OutcomeForbidden}
	actor, subject, senderInfo, ok := r.owner(instance, sourceContext)
	if !ok {
		return result, nil
	}
	actor.Chat = chat
	store := r.host.messages
	if store == nil || r.host.messageRights == nil {
		result.Outcome = msg.OutcomeUnavailable
		messageRefused("send", "store", result.Outcome, nil)
		return result, nil
	}
	if replay, found := store.lookupReceipt(r.ctx, actor, request); found {
		if replay.Outcome == msg.OutcomeSent && request.Withdraw != "" {
			if record, key, e := store.readByID(r.ctx, replay.MessageID); e == nil && record != nil {
				if e = store.completeWithdraw(r.ctx, record, key); e != nil {
					r.reportMessageError("cancellation recovery", e)
				}
			}
		}
		return r.projectSendReceipt(replay), nil
	}
	if chat != nil && !r.host.directory.currentChatRoute(r.ctx, actor) {
		return result, nil
	}
	now := store.now().UnixMilli()
	if reason := messageSendInvalidReason(request, now); reason != "" {
		result.Outcome, result.Reason = msg.OutcomeInvalid, reason
		return result, nil
	}
	if request.Withdraw != "" {
		return r.withdrawMessage(instance, sourceContext, actor, request)
	}
	// attach-* contexts are retired (architect ruling 1, AB-1s): every
	// conversation is named by its chat-* context. A chat-* context that is
	// neither retained nor open must be a discovered conversation in the
	// sender's project, or the Send refuses at once instead of queueing.
	if messageAttachContext(request.Context) {
		result.Outcome, result.Reason = msg.OutcomeUnavailable, "session_unknown"
		return result, nil
	}
	var receiver applicationAgentImage
	targetResult := r.host.directory.currentAgentEnrollmentImage(r.ctx, strings.TrimPrefix(request.To, "app:"), &receiver)
	if targetResult.Enrollment == nil {
		result.Outcome = msg.OutcomeUnavailable
		messageRefused("send", "receiver_enrollment", result.Outcome, fmt.Errorf("%v %s: %w", targetResult.Outcome, targetResult.Reason, messageContextCause(r.ctx)))
		if request.Kind == msg.KindReply && targetResult.Outcome == applications.OutcomeUnknown {
			// A reply to an asker whose app is gone says so at once.
			result.Reason = string(msg.UndeliveredReasonReceiverRemoved)
		}
		return result, nil
	}
	target := *targetResult.Enrollment
	var err error
	if !messageSendTargetEligibleTo(actor, senderInfo, target, receiver, request.Context) {
		result.Reason = messageIneligibleReason(target, receiver)
		return result, nil
	}
	contextID := ""
	var question *messageRecord
	questionKey := ""
	var answeredNote messagePointer
	if request.Kind == msg.KindReply {
		question, questionKey, err = store.readByID(r.ctx, request.ReplyTo)
		if err != nil {
			result.Outcome = msg.OutcomeUnavailable
			messageRefused("send", "question_read", result.Outcome, err)
			return result, nil
		}
		if question == nil || question.Actor.Account != actor.Account {
			return result, nil
		}
		original, e := decodeRetainedMessageRequest(question.Spec)
		if e != nil {
			result.Outcome = msg.OutcomeUnavailable
			messageRefused("send", "question_decode", result.Outcome, e)
			return result, nil
		}
		if original.Context != sourceContext || request.To != "app:"+question.Actor.Application || request.Context != question.Actor.returnContext() {
			return result, nil
		}
		answerer, e := store.inboxProgramCounts(r.ctx, actor.Account, actor.Program, sourceContext, question.Receiver)
		if e != nil {
			result.Outcome = msg.OutcomeUnavailable
			messageRefused("send", "answerer_programs", result.Outcome, e)
			return result, nil
		}
		asker, e := store.inboxProgramCounts(r.ctx, actor.Account, receiver.Program, request.Context, question.Actor.Program)
		if e != nil {
			result.Outcome = msg.OutcomeUnavailable
			messageRefused("send", "asker_programs", result.Outcome, e)
			return result, nil
		}
		if !answerer || !asker {
			return result, nil
		}
		if original.Kind != msg.KindQuestion {
			result.Outcome = msg.OutcomeInvalid
			return result, nil
		}
		contextID = question.ContextID
	} else if request.ReplyTo != "" {
		// A note may answer a note addressed to this chat, in its thread:
		// back to the note's sender chat, under the note's thread ID.
		threadID, note, outcome := r.noteReplyThread(actor, sourceContext, request, receiver)
		if outcome != msg.OutcomeSent {
			result.Outcome = outcome
			return result, nil
		}
		contextID, answeredNote = threadID, note
	}
	held := false
	r.host.messageRights.prepareAgentMessageClass(r.ctx)
	decision := r.host.messageRights.decide(r.ctx, subject, ActionApplicationMessage, request.To)
	if decision.Outcome == rights.DecisionOutcomeNotGranted {
		peer, e := r.call.Peer()
		if e != nil || r.host.messageRights.firstUse == nil {
			result.Outcome = msg.OutcomeUnavailable
			messageRefused("send", "first_use_question", result.Outcome, e)
			result.Refusal = messageRightsRefusal(decision)
			return result, nil
		}
		questionID := r.host.messageRights.firstUse(r.ctx, subject, requesterPublisher(peer), ActionApplicationMessage, request.To)
		if questionID == "" {
			decision = r.host.messageRights.decide(r.ctx, subject, ActionApplicationMessage, request.To)
		} else {
			held = true
		}
	}
	if !held && decision.Outcome != rights.DecisionOutcomePermitted {
		if decision.Outcome == rights.DecisionOutcomeUnavailable || decision.Outcome == rights.DecisionOutcomeNotGranted {
			result.Outcome = msg.OutcomeUnavailable
			messageRefused("send", "message_permit", result.Outcome, fmt.Errorf("decision %v: %w", decision.Outcome, messageContextCause(r.ctx)))
		}
		result.Refusal = messageRightsRefusal(decision)
		return result, nil
	}
	// Resolved only once the direction's message permit admits the Send, or
	// holds it for the person: an unpermitted sender never starts a discovery.
	var discovered *applicationAttachSession
	// A retired chat answers as an unknown one, except to a sender with a
	// settled permit that may reach that chat.
	mayLearnRetired := func() bool {
		if held {
			return false
		}
		if messageSendTargetEligible(actor, senderInfo, target, receiver) {
			return true
		}
		same, err := r.host.messageSameAppInProject(r.ctx, actor, receiver.Program, request.Context)
		return err == nil && same
	}
	if request.Kind != msg.KindReply && messageCanonicalChatContext(request.Context) {
		known := false
		if store.requestToLauncherChat(r.ctx, &request) {
			row, err := store.launcherDeliveryTarget(r.ctx, actor.Account, receiver.Program, request.Context)
			if err != nil {
				result.Outcome = msg.OutcomeUnavailable
				messageRefused("send", "launcher_chat", result.Outcome, err)
				if errors.Is(err, errMessageChatRetired) {
					result.Reason = "session_unknown"
					if mayLearnRetired() {
						result.Reason = string(msg.UndeliveredReasonReceiverGone)
					}
				}
				return result, nil
			}
			known = row.Box != ""
		}
		if !known {
			// A Send held for the person's permit starts no discovery.
			known, found, err := r.host.messageChatKnown(r.ctx, actor, strings.TrimPrefix(request.To, "app:"), request.Context, !held)
			if err != nil {
				result.Outcome = msg.OutcomeUnavailable
				messageRefused("send", "chat_known", result.Outcome, err)
				if errors.Is(err, errMessageChatArchived) {
					result.Reason = "session_unknown"
					if mayLearnRetired() {
						result.Reason = string(msg.UndeliveredReasonContextClosed)
					}
				}
				return result, nil
			}
			if !known && found == nil {
				log.Printf("messages: %s has no open, retained or discovered chat %s; held for a permit: %t", request.To, request.Context, held)
				result.Outcome, result.Reason = msg.OutcomeUnavailable, "session_unknown"
				return result, nil
			}
			discovered = found
		}
	}
	// A same-app message reaches only chats of the sender's own project.
	if !messageSendTargetEligible(actor, senderInfo, target, receiver) {
		same, err := r.host.messageSameAppInProjectAfterDiscovery(r.ctx, actor, strings.TrimPrefix(request.To, "app:"), receiver.Program, request.Context)
		if err != nil {
			result.Outcome = msg.OutcomeUnavailable
			messageRefused("send", "chat_projects", result.Outcome, err)
			return result, nil
		}
		if !same {
			result.Outcome, result.Reason = msg.OutcomeUnavailable, "session_unknown"
			return result, nil
		}
	}
	allowed, err := r.host.directory.withNativeMessageOwner(r.ctx, r.call, instance, sourceContext, []applications.AgentEnrollment{target}, func(_ *nativeInbox) error {
		if chat != nil && !r.host.directory.currentChatRouteLocked(actor) {
			result.Outcome = msg.OutcomeForbidden
			return nil
		}
		var replyTarget *messageReplyTarget
		if question != nil {
			replyTarget = &messageReplyTarget{key: questionKey, token: question.Token}
		}
		// A woken turn sends with its origin chain (VISION 2026-10-31). The
		// row belongs to the woken inbox: a chat sends from its source
		// context and returns to the canonical chat context it was woken on.
		origin := withMessageOrigin(r.ctx, r.host.directory.messageWakes.origin(actor.Application, actor.returnContext(), r.host.directory.now()))
		result = store.acceptReply(origin, actor, receiver.Program, request, held, contextID, replyTarget)
		return nil
	})
	if err != nil {
		result.Outcome = msg.OutcomeUnknown
		messageRefused("send", "chat_owner", result.Outcome, err)
	} else if !allowed {
		result.Outcome = msg.OutcomeForbidden
	}
	if result.Outcome == msg.OutcomeUnavailable && result.Reason == string(msg.UndeliveredReasonReceiverGone) && !mayLearnRetired() {
		// The launcher chat retired after the check above.
		result.Reason = "session_unknown"
	}
	// The accepted message's records and its receipt's audit flush finish
	// even when the caller leaves now.
	r, finished := r.finishing()
	defer finished()
	if result.Outcome == msg.OutcomeSent && !result.AwaitingPermission && question != nil {
		// Acceptance remains canonical even if the outgoing state projection needs
		// recovery. Never relabel an accepted reply as an absent request.
		if err = store.transitionState(r.ctx, questionKey, question, "complete"); err != nil && r.host.report != nil {
			r.host.report(fmt.Errorf("messages: reply state projection unavailable"))
		}
		// A reply proves its question reached the receiver, also when the
		// receiver never acknowledged the body page it read (owner, R19b: a
		// question answered with a reply expired as undelivered).
		if err = store.finishDelivery(r.ctx, questionKey, question.Token, msg.DeliveryDelivered, ""); err != nil && r.host.report != nil {
			r.host.report(fmt.Errorf("messages: replied question delivery unavailable"))
		}
	}
	// A note answered by its own receiver reached that receiver, also when
	// the receiver never acknowledged the body page it read.
	if result.Outcome == msg.OutcomeSent && !result.AwaitingPermission && answeredNote.Key != "" {
		if err = store.finishDelivery(r.ctx, answeredNote.Key, answeredNote.Token, msg.DeliveryDelivered, ""); err != nil && r.host.report != nil {
			r.host.report(fmt.Errorf("messages: replied note delivery unavailable"))
		}
	}
	// A question to a discovered conversation promotes it to a retained
	// chat, whose existing start path then decides; a note writes nothing.
	if result.Outcome == msg.OutcomeSent && discovered != nil && request.Kind == msg.KindQuestion {
		if err := r.host.promoteDiscoveredChat(r.ctx, receiver, *discovered); err != nil {
			r.reportMessageError("discovered chat promotion", err)
		}
	}
	// The two chats now share a thread: each lists the other with its title.
	if result.Outcome == msg.OutcomeSent && request.Withdraw == "" {
		sender := messageChat{Program: "app:" + actor.Application, Context: actor.returnContext()}
		if err := store.noteThread(r.ctx, actor.Account, sender, messageChat{Program: request.To, Context: request.Context}, store.now().UnixMilli()); err != nil {
			r.reportMessageError("thread index", err)
		}
	}
	return r.projectSendReceipt(result), nil
}

// messageSameAppReceivers admits other conversations of the sender's own
// app as receivers (owner, 2026-11-09). The person grants app:X → app:X
// through request access (done/AB-1s.md,
// architect ruling 2026-11-09: same-app messaging on).
var messageSameAppReceivers = true

// messageSendTargetEligibleTo also admits another conversation of the
// sender's own app (owner, 2026-11-09): a chat-* context other than the
// sender's own. An empty context admits the app for listing, whose rows leave
// out the sender's own conversation.
func messageSendTargetEligibleTo(actor messageActor, sender applicationAgentAdmission, target applications.AgentEnrollment, receiver applicationAgentImage, contextName string) bool {
	if messageSendTargetEligible(actor, sender, target, receiver) {
		return true
	}
	if !messageSameAppReceivers || target.State != applications.AgentEnrollmentStateEnrolled || receiver.Program == "" || target.Application != sender.Enrollment.Application {
		return false
	}
	// Only a bound conversation can tell its own chat from another's.
	if !messageCanonicalChatContext(actor.returnContext()) {
		return false
	}
	return contextName == "" || messageCanonicalChatContext(contextName) && !messageOwnContext(actor, contextName)
}

// messageIneligibleReason names why a receiver cannot take this sender's
// message: its kept connector is not the file at its path now
// (receiver_not_enrolled), or it is the sender's own program or chat
// (receiver_is_sender). Display data; it grants nothing.
func messageIneligibleReason(target applications.AgentEnrollment, receiver applicationAgentImage) string {
	if target.State != applications.AgentEnrollmentStateEnrolled || receiver.Program == "" {
		return "receiver_not_enrolled"
	}
	return "receiver_is_sender"
}

// messageOwnContext reports the sender's own conversation.
func messageOwnContext(actor messageActor, contextName string) bool {
	return contextName == actor.returnContext() || contextName == actor.Context
}

// Prepare and Send share the native image/actor exclusion. Listing one's own
// inbox supplies observation only and never makes it a send destination.
func messageSendTargetEligible(actor messageActor, sender applicationAgentAdmission, target applications.AgentEnrollment, receiver applicationAgentImage) bool {
	return target.State == applications.AgentEnrollmentStateEnrolled && receiver.Program != "" && receiver.Key != sender.Image.Key && !oasetup.SamePrograms(actor.Program, receiver.Program)
}

func (r *messagesReceiver) Wait(instance, contextName string, view msg.View, after, revision string, waitMs int64) (msg.Page, error) {
	if waitMs < 0 || waitMs > 30000 {
		return messageEmptyPage(msg.OutcomeInvalid), nil
	}
	if view == msg.ViewHeaders {
		if instance != "" || after != "" {
			return messageEmptyPage(msg.OutcomeInvalid), nil
		}
		return r.headersWait(contextName, revision, waitMs), nil
	}
	if view != msg.ViewBody || instance == "" || revision != "" {
		return messageEmptyPage(msg.OutcomeInvalid), nil
	}
	if r.host.messages == nil {
		return messageEmptyPage(msg.OutcomeUnavailable), nil
	}
	page := messageEmptyPage(msg.OutcomeUnavailable)
	var handed messageHandedPage
	var stopWatching func()
	var watchErr error
	defer func() {
		if stopWatching != nil {
			stopWatching()
		}
	}()
	waiting, endWait := r.host.directory.nativeWaitContext(r.ctx)
	defer endWait()
	// Only this Wait's first read commits the page its process was answered
	// with before; a reread never commits a page this Wait has not answered.
	commit := true
	outcome, err := r.host.messages.gate.Wait(waiting, time.Duration(waitMs)*time.Millisecond, watch.Probe{
		Read: func() (bool, error) {
			var e error
			page, e = r.bodySnapshot(instance, contextName, after, commit, &handed)
			commit = false
			return len(page.Messages) > 0 || page.Outcome != msg.OutcomePage, e
		},
		Recheck: func() error {
			if watchErr != nil {
				return watchErr
			}
			if messageWaitRecheckFault != nil {
				if err := messageWaitRecheckFault(); err != nil {
					return err
				}
			}
			if page.Outcome != msg.OutcomePage && page.Outcome != msg.OutcomeGap {
				return nil
			}
			_, _, _, ok := r.owner(instance, contextName)
			if !ok {
				return errors.New("messages: native inbox ownership ended")
			}
			return nil
		},
		Deadline: func() time.Time {
			if stopWatching == nil && watchErr == nil {
				actor, _, _, ok := r.owner(instance, contextName)
				if !ok {
					watchErr = errors.New("messages: native inbox ownership ended")
				} else {
					r.host.directory.reconnectServed(r.ctx, instance, contextName)
					stopWatching, watchErr = r.watchMessages(actor)
				}
				if watchErr != nil {
					// Failed admission has no watch event to wake this call.
					endWait()
				}
			}
			return time.Time{} // Empty bodies change through the store gate.
		},
	})
	if err != nil || watchErr != nil || outcome == watch.Busy || outcome == watch.Failed {
		return messageEmptyPage(msg.OutcomeUnavailable), nil
	}
	// Read state belongs to the service: the
	// page this Wait answered is read by its process, whose next Wait commits
	// it. A gap page carries the live page and is answered as an ok page is.
	if page.Outcome == msg.OutcomePage || page.Outcome == msg.OutcomeGap {
		r.host.messages.markAnswered(r.ctx, handed.account, handed.program, handed.context, page.Cursor, handed.owner)
		actor, _, _, ok := r.owner(instance, contextName)
		if ok {
			r.host.directory.reconnectServed(r.ctx, instance, contextName)
		}
		if ok && len(page.Messages) > 0 {
			// A process that reads a page can read: its chat's waiting
			// keys are offered to it again.
			r.host.messages.wakeOffers.read(messageWakeBinding(actor), messageOwnerProcessOf(handed.owner))
		}
		if ok && handsPeerMessage(page, actor.Application, actor.Context) {
			// A turn that has read a message from anyone but this chat
			// answers no approval on the person's start.
			r.host.directory.personTurns.end(actor.Application, actor.Context)
		}
	}
	return page, nil
}

// handsPeerMessage reports whether page carries a message a peer sent: any
// message but a delivery report that did not come from this very chat,
// contextName of application, on this PC. Another chat of the same
// app is a peer, and so is a paired PC, whatever label it claims.
func handsPeerMessage(page msg.Page, application, contextName string) bool {
	for _, m := range page.Messages {
		h := m.Header
		if h.Delivery == nil && h.From != "" && (h.From != "app:"+application || h.FromContext != contextName || h.RemoteOrigin != nil) {
			return true
		}
	}
	return false
}

// messageHandedPage is the incoming bodies one body snapshot persisted for
// its native owner; Wait marks them shown once it answers with that page.
type messageHandedPage struct {
	account, program, context, owner string
	refs                             []messagePointer
}

// messageWaitRecheckFault is an inert test seam: a failing final recheck.
var messageWaitRecheckFault func() error

func (r *messagesReceiver) bodySnapshot(instance, contextName, after string, commit bool, handed *messageHandedPage) (msg.Page, error) {
	*handed = messageHandedPage{}
	page := messageEmptyPage(msg.OutcomeUnavailable)
	actor, _, _, ok := r.owner(instance, contextName)
	if !ok {
		page.Outcome = msg.OutcomeForbidden
		return page, nil
	}
	store := r.host.messages
	if store == nil || r.host.messageRights == nil {
		return page, nil
	}
	// One snapshot reads each sender's and receiver's enrollment once.
	pass := newMessageProgressPass()
	// Fail open: a held message that cannot be settled now stays held.
	if err := r.host.releaseHeldMessages(r.ctx, actor.Account, actor.Program, contextName, pass); err != nil {
		r.reportMessageError("held messages", err)
	}
	refs, err := store.queueCandidates(r.ctx, actor.Account, actor.Program, contextName)
	if err != nil {
		r.reportMessageError("incoming queue", err)
		return page, nil
	}
	// A woken turn reads the waiting messages of its own level; any other turn reads every level. A
	// chat whose program keeps its own tools runs every woken turn at full
	// level.
	only := store.wokenLevel(r.ctx, actor)
	if only != nil && !*only && !r.host.holdsReplyOnly(r.ctx, actor.Application) {
		full := true
		only = &full
	}
	permitted, levels := map[string]string{}, map[string]bool{}
	senderLevels := messageLevelMemo{}
	for _, ref := range refs {
		record, e := store.readRecord(r.ctx, ref.Key)
		if e != nil {
			return page, nil
		}
		if record == nil || record.Token != ref.Token {
			continue
		}
		_, allowed, e := r.host.reconcileForRead(r.ctx, ref.Key, record, pass)
		if e != nil {
			r.reportMessageError("incoming state", e)
			return page, nil
		}
		if allowed {
			permitted[ref.Key] = ref.Token
			if only != nil {
				levels[ref.Key] = senderLevels.of(r.ctx, r.host, record, actor)
			}
		}
	}
	outgoing, e := store.messageEventCandidates(r.ctx, actor, store.stateEventCheckFor(actor))
	if e != nil {
		r.reportMessageError("outgoing events", e)
		return page, nil
	}
	for _, event := range outgoing {
		if event.DeliveryReport != "" {
			permitted[event.Key] = event.Token
			continue
		}
		record, e := store.readRecord(r.ctx, event.Key)
		if e != nil {
			return page, nil
		}
		if record == nil || record.Token != event.Token {
			return page, nil
		}
		incoming, e := store.messageEventReceiverFor(r.ctx, record, actor)
		if e != nil {
			return page, nil
		}
		allowed := !incoming || record.Acked
		if incoming && !record.Acked {
			_, allowed, e = r.host.reconcileForRead(r.ctx, event.Key, record, pass)
			if e != nil {
				return page, nil
			}
		}
		if allowed {
			permitted[event.Key] = event.Token
		}
	}
	owned, e := r.host.directory.withNativeMessageOwner(r.ctx, r.call, instance, contextName, nil, func(row *nativeInbox) error {
		owner := messageDeliveryOwner(row.session, row.instance, row.process)
		var refs []messagePointer
		page, refs = store.deliveryRun(r.ctx, actor.Account, actor.Program, contextName, owner, after, commit, permitted, outgoing, levels, only)
		*handed = messageHandedPage{account: actor.Account, program: actor.Program, context: contextName, owner: owner, refs: refs}
		return nil
	})
	if e != nil {
		page.Outcome = msg.OutcomeUnknown
		return page, nil
	}
	if !owned {
		page.Outcome = msg.OutcomeForbidden
		return page, nil
	}
	return page, nil
}
