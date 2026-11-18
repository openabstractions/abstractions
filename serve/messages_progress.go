package main

import (
	"context"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"log/slog"
	"strings"
	"sync"

	asks "github.com/openabstractions/abstraction-asks/go"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	rightspolicy "github.com/openabstractions/abstraction-rights/go"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// Reconciliation observes existing person decisions; it grants nothing and
// performs no body delivery, acknowledgment, presence or inbox mutation.
// Call only outside native admission, Book and CAS callbacks.
func (h *applicationsHost) reconcileMessageState(ctx context.Context, key string, record *messageRecord) (messageState, bool, error) {
	return h.reconcileMessageStateIn(ctx, key, record, nil)
}

// releaseHeldMessages reconciles the receiving chat's held messages with the
// person's current answer, so a read finds each message the person allowed
// in the chat's queue.
func (h *applicationsHost) releaseHeldMessages(ctx context.Context, account, receiver, contextName string, pass *messageProgressPass) error {
	store := h.messages
	refs, err := store.heldCandidates(ctx, account, receiver, contextName)
	if err != nil {
		return err
	}
	for _, ref := range refs {
		if ref.Pending {
			continue
		}
		record, err := store.readRecord(ctx, ref.Key)
		if err != nil {
			return err
		}
		if record == nil || record.Token != ref.Token {
			continue
		}
		if _, _, err := h.reconcileForRead(ctx, ref.Key, record, pass); err != nil {
			return err
		}
	}
	return nil
}

// errMessageAgentUnavailable is the error of a message whose sender's or
// receiver's enrollment could not be read.
var errMessageAgentUnavailable = errors.New("messages: current agent metadata unavailable")

// errMessageSenderWaits is a kept message that waits only for its sender's
// image to be the one Rights pinned. A read leaves it out of its page; the
// progress worker tries it again, further apart each time.
var errMessageSenderWaits = errors.New("messages: the message waits until its sender's changed program is accepted")

// reconcileForRead is reconcileMessageStateIn for a read: a message that waits
// for its sender's image, or for its receiver's enrollment to follow a
// replaced file, is left out, with no error.
func (h *applicationsHost) reconcileForRead(ctx context.Context, key string, record *messageRecord, pass *messageProgressPass) (messageState, bool, error) {
	state, allowed, err := h.reconcileMessageStateIn(ctx, key, record, pass)
	if errors.Is(err, errMessageSenderWaits) || errors.Is(err, errMessageReceiverFollowing) {
		return state, false, nil
	}
	return state, allowed, err
}

// messageSender is what one pass knows about a message's sender: its app's
// current image, whether the app is enrolled, and whether the sender counts
// only through the inbox its chat carried to that image.
type messageSender struct {
	image    applicationAgentImage
	enrolled bool
	moved    bool
}

// messageSenderOf reads the sender of record for pass.
func (h *applicationsHost) messageSenderOf(ctx context.Context, pass *messageProgressPass, record *messageRecord) (messageSender, error) {
	var sender messageSender
	source := h.agentEnrollment(ctx, pass, record.Actor.Application, &sender.image)
	if source.Outcome == applications.OutcomeUnavailable {
		return sender, errors.Join(errMessageAgentUnavailable, ctx.Err())
	}
	sender.enrolled = source.Enrollment != nil && source.Enrollment.State == applications.AgentEnrollmentStateEnrolled
	if sender.enrolled && record.Actor.Remote == nil && !oasetup.SamePrograms(sender.image.Program, record.Actor.Program) {
		moved, err := h.messages.inboxProgramCounts(ctx, record.Actor.Account, sender.image.Program, record.Actor.returnContext(), record.Actor.Program)
		if err != nil {
			return sender, err
		}
		sender.moved = moved
	}
	return sender, nil
}

// messageSubject is the subject a message's permission is decided and asked
// for: the program the sender was seen at, or the app's current image when
// the sender counts only through the inbox its chat carried to that image,
// which holds the former program's rules.
func messageSubject(record *messageRecord, sourceImage applicationAgentImage, sourceMoved bool) rights.Subject {
	subject := rights.Subject{Account: record.Actor.Account, Program: record.Actor.ObservedProgram}
	if subject.Program == "" {
		subject.Program = record.Actor.Program
	}
	if sourceMoved {
		subject.Program = sourceImage.Program
	}
	return subject
}

// messagePublisher is the signer evidence of a message's question: the
// enrolled image's publisher when subject is that image's program, and none
// otherwise.
func messagePublisher(subject rights.Subject, sourceImage applicationAgentImage, sourceEnrolled bool) func() asks.Publisher {
	if !sourceEnrolled || sourceImage.Program == "" || !oasetup.SamePrograms(subject.Program, sourceImage.Program) {
		return requesterPublisher(nil)
	}
	publisher := sourceImage.Publisher
	return func() asks.Publisher { return publisher }
}

// messageRefusalCheck names the check that refused a message.
func messageRefusalCheck(refused, invalidReply, sourceCurrent, targetCurrent bool) string {
	switch {
	case refused:
		return "refused_before"
	case invalidReply:
		return "invalid_reply"
	case !sourceCurrent:
		return "sender_not_enrolled"
	case !targetCurrent:
		return "receiver_not_enrolled"
	}
	return "rights"
}

// messageProgressPass is one bounded progress pass's observation of agent
// enrollments. The records of one live slice name the same few agents; each
// enrollment read takes the directory lock and reads the registration store
// under it, then checks the registered image, which a changed file stamp or a
// minute's age verifies again in full (admittedAgentImage). One pass reads
// each agent once, so a slice of live records fits the worker's budget instead
// of exceeding it on every tick. A pass lasts at most that budget; the next
// pass observes again. A body or headers read keeps one for the records it
// reconciles.
type messageProgressPass struct {
	mu     sync.Mutex
	agents map[string]messageProgressAgent
	// parent and calls are the context the pass's decisions came under and
	// that context with the pass's record of program files read
	// (identity.WithCallPrograms): the decisions of one pass read each
	// program file's identity, image and signature once.
	parent, calls context.Context
}

type messageProgressAgent struct {
	result applications.AgentEnrollmentResult
	image  applicationAgentImage
}

func newMessageProgressPass() *messageProgressPass {
	return &messageProgressPass{agents: map[string]messageProgressAgent{}}
}

// programs is ctx carrying the pass's record of program files read. A nil
// pass, or a pass under another context, reads every time.
func (p *messageProgressPass) programs(ctx context.Context) context.Context {
	if p == nil {
		return ctx
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.calls == nil || p.parent != ctx {
		p.parent, p.calls = ctx, identity.WithCallPrograms(ctx)
	}
	return p.calls
}

// agentEnrollment is currentAgentEnrollmentImage, read at most once per pass
// for each application. A nil pass reads every time.
func (h *applicationsHost) agentEnrollment(ctx context.Context, pass *messageProgressPass, name string, capture *applicationAgentImage) applications.AgentEnrollmentResult {
	if pass == nil {
		return h.directory.currentAgentEnrollmentImage(ctx, name, capture)
	}
	pass.mu.Lock()
	v, ok := pass.agents[name]
	pass.mu.Unlock()
	if !ok {
		v.result = h.directory.currentAgentEnrollmentImage(ctx, name, &v.image)
		// An observation cut short by the pass budget is not retained.
		if ctx.Err() == nil {
			pass.mu.Lock()
			pass.agents[name] = v
			pass.mu.Unlock()
		}
	}
	if capture != nil {
		*capture = v.image
	}
	return v.result
}

// errMessageReceiverFollowing is a record whose receiver's enrollment has
// not followed its replaced file yet.
var errMessageReceiverFollowing = errors.New("messages: the receiver's enrollment is following its replaced file")

func (h *applicationsHost) reconcileMessageStateIn(ctx context.Context, key string, record *messageRecord, pass *messageProgressPass) (messageState, bool, error) {
	ctx = pass.programs(ctx)
	if record.Actor.Remote != nil {
		return h.reconcileRemoteMessage(ctx, key, record)
	}
	store := h.messages
	if store == nil || h.messageRights == nil {
		return messageState{}, false, errors.New("messages: state owner unavailable")
	}
	if record.Control {
		err := store.completeWithdraw(ctx, record, key)
		return messageState{}, false, err
	}
	state, err := store.currentState(ctx, key, record)
	if err != nil {
		return state, false, err
	}
	request, err := decodeRetainedMessageRequest(record.Spec)
	if err != nil {
		return state, false, err
	}
	if archived, err := store.finishRetiringMessage(ctx, key, record, request); err != nil {
		return state, false, err
	} else if archived != nil {
		state.Refused, state.Held = archived.Refused, false
		return state, false, nil
	}
	sender, err := h.messageSenderOf(ctx, pass, record)
	if err != nil {
		return state, false, err
	}
	var targetImage applicationAgentImage
	target := h.agentEnrollment(ctx, pass, strings.TrimPrefix(request.To, "app:"), &targetImage)
	sourceImage, sourceEnrolled, sourceMoved := sender.image, sender.enrolled, sender.moved
	// A receiver whose enrollment cannot be read is unknown: its message is
	// neither delivered nor refused for the receiver, and the checks that
	// depend on the sender and the clock alone still run.
	targetUnknown := target.Outcome == applications.OutcomeUnavailable
	targetEnrolled := target.Enrollment != nil && target.Enrollment.State == applications.AgentEnrollmentStateEnrolled
	// A program counts for the app's current image at an inbox the image's
	// chat row carried from it (sourceMoved).
	sourceCurrent := sourceEnrolled && oasetup.SamePrograms(sourceImage.Program, record.Actor.Program)
	targetCurrent := targetEnrolled && oasetup.SamePrograms(targetImage.Program, record.Receiver)
	if targetEnrolled && !targetCurrent {
		if targetCurrent, err = store.inboxProgramCounts(ctx, record.Actor.Account, targetImage.Program, request.Context, record.Receiver); err != nil {
			return state, false, err
		}
	}
	current := (sourceCurrent || sourceMoved) && targetCurrent
	// An app that still stands and keeps its connection, while its current
	// image waits for the person's Connect, is still registered: a message
	// it sent or is to receive waits, and the next pass after the Connect
	// carries it on. So does a message to a receiver that is unknown. Its
	// question still fails at answer_by, and a refused permission still
	// refuses it.
	sidesWait := false
	if !current && !record.Refused {
		waits := true
		for _, side := range []struct {
			current bool
			name    string
		}{{sourceCurrent || sourceMoved, record.Actor.Application}, {targetCurrent || targetUnknown, strings.TrimPrefix(request.To, "app:")}} {
			if side.current || !waits {
				continue
			}
			w, ok := h.directory.agentAwaitsConnect(ctx, side.name)
			if !ok {
				return state, false, errors.Join(errors.New("messages: current agent metadata unavailable"), ctx.Err())
			}
			waits = w
		}
		sidesWait = waits
	}
	subject := messageSubject(record, sourceImage, sourceMoved)
	var decision rights.Decision
	if sourceCurrent && subject.Program == sourceImage.Program && sourceImage.Hash != "" {
		check, cancel := decisionStep(ctx)
		var waits error
		decision, waits = h.messageRights.policy.DecideRetainedMessageContext(check, subject, request.To, sourceImage.Hash, sourceImage.imageSize)
		cancel()
		if errors.Is(waits, rightspolicy.ErrSenderImageWaits) {
			// The sender's permission allows the message once its image and
			// pin agree. Reads leave it out; progress tries it again.
			return state, false, errMessageSenderWaits
		}
		check, cancel = decisionStep(ctx)
		decision = h.messageRights.servingStanding(check, subject, ActionApplicationMessage, request.To, decision)
		cancel()
	} else {
		decision = h.messageRights.decide(ctx, subject, ActionApplicationMessage, request.To)
	}
	if decision.Outcome == rights.DecisionOutcomeUnavailable {
		return state, false, errors.Join(errors.New("messages: current permission unavailable"), ctx.Err())
	}
	permitted := current && decision.Outcome == rights.DecisionOutcomePermitted
	invalidReply := false
	if request.Kind == msg.KindReply && state.Held {
		question, qkey, e := store.readByID(ctx, request.ReplyTo)
		if e != nil {
			return state, false, e
		}
		if question == nil {
			invalidReply = true
		} else {
			qstate, e := store.currentState(ctx, qkey, question)
			if e != nil {
				return state, false, e
			}
			qrequest, e := decodeRetainedMessageRequest(question.Spec)
			if e != nil {
				return state, false, e
			}
			intent, e := store.questionTerminalIntent(ctx, qstate)
			if e != nil {
				return state, false, e
			}
			authorized := qstate.AcceptedTerminal == "complete" && qstate.ReplyKey == key && qstate.ReplyToken == record.Token
			invalidReply = !authorized && (intent == "cancel" || (messageTerminal(qstate.TaskState) && qstate.TaskState != msg.TaskStateCompleted) || qrequest.AnswerByUnixMs <= store.now().UnixMilli())
		}
	}
	// A receiver whose replaced file its enrollment may still follow is no
	// cause for a refusal: the record waits, and the follow's change or the
	// growing retry decides it again. Its question still fails at answer_by.
	follow := sourceCurrent && !targetCurrent && !record.Refused && !invalidReply &&
		(decision.Outcome == rights.DecisionOutcomePermitted || state.Held && decision.Outcome == rights.DecisionOutcomeNotGranted) &&
		h.directory.agentImageFollowing(ctx, strings.TrimPrefix(request.To, "app:"), record.Receiver, targetImage.Key)
	sidesWaitOn := sidesWait && !invalidReply && decision.Outcome != rights.DecisionOutcomeDenied
	operation, cause := "", ""
	if messageAwaitsFirstUse(record, state, current, invalidReply, decision, h.messageRights.firstUse != nil) {
		operation = "hold"
	} else if record.Refused || invalidReply || !current && !follow && !sidesWaitOn || decision.Outcome == rights.DecisionOutcomeDenied || (!state.Held && decision.Outcome == rights.DecisionOutcomeNotGranted && !sidesWaitOn) {
		operation = "refuse"
		cause = messageRefusalCheck(record.Refused, invalidReply, sourceCurrent || sidesWait, targetCurrent || sidesWait)
		if invalidReply {
			permitted = false
		}
	} else if state.Held && permitted {
		operation = "release"
	}
	if operation != "" {
		if operation == "refuse" && !record.Alias {
			reason := msg.UndeliveredReasonRefused
			if !targetCurrent && !sidesWait {
				reason = msg.UndeliveredReasonReceiverRemoved
			}
			if !sourceCurrent && !sidesWait {
				if err = store.markSenderRemoved(ctx, key, record.Token); err != nil {
					return state, false, err
				}
			}
			refusal := messageRefusalCause{Decision: decision.Outcome.String(), Cause: cause}
			if err = store.finishRefusedDelivery(ctx, key, record.Token, reason, refusal); err != nil {
				return state, false, err
			}
		}
		if err = store.transitionState(ctx, key, record, operation); err != nil {
			if errors.Is(err, errMessageEventsFull) {
				state.Refused = operation == "refuse"
				return state, false, nil
			}
			return state, false, err
		}
		if operation == "hold" {
			// The person is asked once, after the message waits again.
			if h.messageRights.firstUse(ctx, subject, messagePublisher(subject, sourceImage, sourceEnrolled), ActionApplicationMessage, request.To) == "" {
				slog.Warn("messages: a message waits for permission and its question could not be asked", "message", key)
			}
		}
		if operation == "release" {
			if err := store.publishReleaseReport(ctx, key, record, request); err != nil && h.report != nil {
				h.report(fmt.Errorf("messages: release notice: %w", err))
			}
		}
		state, err = store.currentState(ctx, key, record)
		if err != nil {
			return state, false, err
		}
	}
	// A message the person allowed joins its receiving chat's queue.
	if record.Held && !state.Held && !state.Refused && !record.Alias && !record.Control {
		if err := store.moveReleasedQueue(ctx, key, record, request); err != nil && h.report != nil {
			h.report(fmt.Errorf("messages: released message queue: %w", err))
		}
	}
	if request.Kind == msg.KindQuestion && !messageTerminal(state.TaskState) {
		intent, e := store.questionTerminalIntent(ctx, state)
		if e != nil {
			return state, false, e
		}
		if intent != "" {
			if err = store.transitionState(ctx, key, record, intent); err != nil {
				return state, false, err
			}
			state, err = store.currentState(ctx, key, record)
			if err != nil {
				return state, false, err
			}
		}
	}
	if request.Kind == msg.KindQuestion && !messageTerminal(state.TaskState) && request.AnswerByUnixMs <= store.now().UnixMilli() {
		if err = store.transitionState(ctx, key, record, "fail"); err != nil {
			return state, false, err
		}
		state, err = store.currentState(ctx, key, record)
	}
	if err == nil && request.Kind == msg.KindReply && permitted && !state.Held && !state.Refused {
		err = store.completeReply(ctx, record, key)
	}
	if err == nil && state.Refused && !record.Alias && !record.Control {
		err = store.finishDelivery(ctx, key, record.Token, msg.DeliveryUndelivered, msg.UndeliveredReasonRefused)
	}
	if err == nil && follow && !state.Refused && !messageTerminal(state.TaskState) {
		err = errMessageReceiverFollowing
	}
	if err == nil && sidesWaitOn && targetUnknown && !follow && !state.Refused && !messageTerminal(state.TaskState) {
		err = errors.Join(errMessageAgentUnavailable, ctx.Err())
	}
	return state, permitted, err
}

type messageProgressRecord struct {
	record          *messageRecord
	answerAt        int64
	waitingReceiver string
	auditPending    bool
}

// Process exactly the canonical occurrence. The caller owns iteration,
// scheduling and the decision about whether this exact occurrence was due.
func (h *applicationsHost) progressMessageRecord(ctx context.Context, ref messagePointer, pass *messageProgressPass) (row messageProgressRecord, result error) {
	s := h.messages
	record, err := s.recordForPointer(ctx, ref)
	if err != nil || record == nil || record.Token != ref.Token {
		return row, err
	}
	row.record = record
	if record.Forward != nil && !record.Alias {
		if err := s.ensureForwardPublication(ctx, ref.Key, record); err != nil {
			if h.report != nil {
				h.report(errors.New("messages: forwarding custody publication pending"))
			}
			return row, err
		}
	}
	now := s.now().UnixMilli()
	var request *msg.SendRequest
	if record.Forward == nil && !record.Lost && !record.Alias && record.ExpiresUnixMs > now {
		request, err = decodeRetainedMessageRequest(record.Spec)
		if err != nil {
			return row, err
		}
		if request.Kind == msg.KindQuestion && request.AnswerByUnixMs > now {
			row.answerAt = request.AnswerByUnixMs
		}
	}
	if record.Delivery != nil && !record.Delivery.Reported {
		if err := s.finishDelivery(ctx, ref.Key, ref.Token, record.Delivery.State, record.Delivery.Reason); err != nil {
			return row, err
		}
	}
	if err := h.flushMessageStartAudit(ctx, ref.Key, record); err != nil {
		return row, err
	}
	if err := h.flushMessageAudit(ctx, ref.Key, ref.Token); err != nil {
		if h.report != nil {
			h.report(errors.New("messages: audit append pending"))
		}
		row.auditPending = true
	}
	if record.ExpiresUnixMs <= s.now().UnixMilli() && s.waitingNoticeNeedsReport(ref.Key, record) {
		if err := h.flushWaitingNoticePostFailure(ctx, ref.Key, ref.Token); err != nil {
			return row, err
		}
	}
	if request == nil || record.ExpiresUnixMs <= s.now().UnixMilli() {
		return row, nil
	}
	state, _, err := h.reconcileMessageStateIn(ctx, ref.Key, record, pass)
	if err != nil {
		if errors.Is(err, errMessageStateInvalid) {
			if err := s.finishDelivery(ctx, ref.Key, ref.Token, msg.DeliveryUndelivered, msg.UndeliveredReasonLost); err != nil {
				return row, err
			}
			// The same-record edge is already owned by this pass, so finish
			// the audit of the terminal decision here before returning.
			row.answerAt = 0
			return row, h.flushMessageAudit(ctx, ref.Key, ref.Token)
		}
		return row, err
	}
	if messageTerminal(state.TaskState) {
		row.answerAt = 0
	}
	if !record.Control && !state.Refused && !messageTerminal(state.TaskState) &&
		messageStartKind(request.Kind.String()) && (record.Start == nil || record.Start.State == "" || record.Start.State == "unknown" || record.Start.State == messageStartWorkNotAllowed || record.Start.State == messageStartWaiting && messageCanonicalChatContext(request.Context) || request.Kind == msg.KindQuestion) {
		// Held questions may own a waiting notice; the same receiver edge
		// closes it if a genuine native presence appears.
		row.waitingReceiver = strings.TrimPrefix(request.To, "app:")
	}
	if err := h.flushMessageAudit(ctx, ref.Key, ref.Token); err != nil {
		return row, err
	}
	row.auditPending = false
	// Canonical refusal notices follow the start decision, owned by its
	// deferred fallback. Other receiving contexts retain their notice order.
	if !messageCanonicalChatContext(request.Context) || record.Start != nil && record.Start.State != "" {
		if err := h.progressMessageNotifications(ctx, ref.Key, record); err != nil {
			return row, err
		}
	}
	if err := h.progressMessageStart(ctx, ref.Key, record); err != nil {
		return row, err
	}
	return row, nil
}

// messageAwaitsFirstUse reports a delivered-to-queue message of current
// apps whose sender holds no permit for it now, such as one that left with
// an earlier image at the person's Connect. It goes back to waiting for
// permission, and its caller asks the person again at first use: an earlier
// answer left with the permit. The check has no side effects.
func messageAwaitsFirstUse(record *messageRecord, state messageState, current, invalidReply bool, decision rights.Decision, canAsk bool) bool {
	return canAsk && current && !invalidReply && !record.Refused && !record.Alias && !record.Acked && !state.Held && !state.Refused &&
		decision.Outcome == rights.DecisionOutcomeNotGranted
}
