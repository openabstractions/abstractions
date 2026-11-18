package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"time"
	"unicode/utf8"

	cas "github.com/openabstractions/abstraction-cas/go"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// One non-plaintext request pin in the question's existing terminal owner.
// Instance binds a possible dispatch to its actual native occurrence; another
// occurrence can read an accepted receipt but cannot dispatch under that pin.
type messageSimpleReplyIntent struct {
	IdempotencyKey        string `json:"RequestKey"`
	Fingerprint, Instance string
}

func messageReplySubject(subject string) string {
	clean := []rune{}
	for _, r := range subject {
		if hiddenDisplayRune(r) {
			continue
		}
		if len(clean) == 76 {
			break
		}
		clean = append(clean, r)
	}
	return "Re: " + string(clean)
}

// messageReplyGrace is how long past the question's answer_by a reply waits
// for the asker's chat to read it (owner R34, 2026-11-12: an answer sent a
// minute after the question expired with it, unread, ten minutes later).
const messageReplyGrace = 24 * time.Hour

// messageReplyExpiry keeps a reply for the asker until its question's own
// expiry or its answer_by plus messageReplyGrace, whichever is later, within
// the seven-day message lifetime counted from the question's acceptance. It
// reads only the question, so a retried reply carries the same request.
func messageReplyExpiry(question *messageRecord, original *msg.SendRequest) int64 {
	expires := max(question.ExpiresUnixMs, original.AnswerByUnixMs+messageReplyGrace.Milliseconds())
	return min(expires, question.AcceptedAt+messageSendLifetimeMs)
}

func simpleReplyKey(actor messageActor, instance, id, body string) string {
	raw, _ := json.Marshal([]string{actor.Application, instance, actor.Context, id, body})
	hash := sha256.Sum256(raw)
	return "reply-" + hex.EncodeToString(hash[:])
}

func (s *messageStore) pinSimpleReply(ctx context.Context, key string, question *messageRecord, instance string, request *msg.SendRequest) (*messageSimpleReplyIntent, msg.Outcome, error) {
	var pin *messageSimpleReplyIntent
	out := msg.OutcomeUnknown
	err := cas.ChangeLimitContext(ctx, s.statePath(key, question.Token), messageStateLimit, func(raw []byte) ([]byte, error) {
		current, err := s.readRecord(ctx, key)
		if err != nil || current == nil || current.Token != question.Token {
			return nil, errors.New("messages: reply question changed")
		}
		original, err := decodeRetainedMessageRequest(current.Spec)
		if err != nil || original.Kind != msg.KindQuestion {
			return nil, errors.New("messages: reply question invalid")
		}
		state, err := readMessageState(raw, current)
		if err != nil {
			return nil, err
		}
		if prior := state.SimpleReply; prior != nil {
			request.IdempotencyKey = prior.IdempotencyKey
			if !messageRequestDigestMatches(prior.Fingerprint, msg.EncodeSendRequest(request)) {
				out = msg.OutcomeConflict
				return raw, nil
			}
			copy := *prior
			pin = &copy
			return raw, nil
		}
		if current.ExpiresUnixMs <= s.now().UnixMilli() || original.AnswerByUnixMs <= s.now().UnixMilli() || state.Held || state.Refused || messageTerminal(state.TaskState) {
			out = msg.OutcomeForbidden
			return raw, nil
		}
		state.SimpleReply = &messageSimpleReplyIntent{IdempotencyKey: request.IdempotencyKey, Fingerprint: messageDigest(string(msg.EncodeSendRequest(request))), Instance: instance}
		copy := *state.SimpleReply
		pin = &copy
		return json.Marshal(state)
	})
	if err != nil {
		return nil, msg.OutcomeUnknown, err
	}
	return pin, out, nil
}

func (r *messagesReceiver) Reply(instance, sourceContext, id, body string) (msg.SendResult, error) {
	result := func(out msg.Outcome) (msg.SendResult, error) { return msg.SendResult{Outcome: out}, nil }
	if r.remote != nil || r.selectedPeer != "" {
		return result(msg.OutcomeForbidden)
	}
	if id == "" || len(id) > 128 || !utf8.ValidString(body) || len(body) > 8192 {
		return result(msg.OutcomeInvalid)
	}
	actor, _, info, ok := r.owner(instance, sourceContext)
	if !ok {
		return result(msg.OutcomeForbidden)
	}
	store := r.host.messages
	if store == nil || r.host.messageRights == nil {
		messageRefused("reply", "store", msg.OutcomeUnavailable, nil)
		return result(msg.OutcomeUnavailable)
	}
	question, key, err := store.readRetainedByID(r.ctx, id)
	if err != nil {
		messageRefused("reply", "question_read", msg.OutcomeUnavailable, err)
		return result(msg.OutcomeUnavailable)
	}
	if question == nil || question.Actor.Account != actor.Account {
		return result(msg.OutcomeForbidden)
	}
	if question.ExpiresUnixMs <= store.now().UnixMilli() {
		return r.reconcileExpiredSimpleReply(actor, instance, sourceContext, body, key, question), nil
	}
	if answerer, err := store.inboxProgramCounts(r.ctx, actor.Account, actor.Program, sourceContext, question.Receiver); err != nil {
		messageRefused("reply", "answerer_programs", msg.OutcomeUnavailable, err)
		return result(msg.OutcomeUnavailable)
	} else if !answerer {
		return result(msg.OutcomeForbidden)
	}
	original, err := decodeRetainedMessageRequest(question.Spec)
	if err != nil {
		messageRefused("reply", "question_decode", msg.OutcomeUnavailable, err)
		return result(msg.OutcomeUnavailable)
	}
	if (original.Kind == msg.KindNote || original.Kind == msg.KindReply) && original.Context == sourceContext {
		return r.replyToNote(actor, instance, sourceContext, body, question, original, info)
	}
	if original.Kind != msg.KindQuestion || original.Context != sourceContext {
		return result(msg.OutcomeForbidden)
	}
	request := msg.SendRequest{To: "app:" + question.Actor.Application, Context: question.Actor.returnContext(), Kind: msg.KindReply, Subject: messageReplySubject(original.Subject), Body: body, IdempotencyKey: simpleReplyKey(actor, instance, id, body), ExpiresUnixMs: messageReplyExpiry(question, original)}
	if remote := question.Actor.Remote; remote != nil {
		if remote.ReceiverKey != info.Image.Key {
			return result(msg.OutcomeForbidden)
		}
		request.PeerKey = remote.PeerKey
		request.ReplyReference = &msg.MessageRef{OwnerPeerKey: remote.LocalKey, MessageID: question.ID}
	} else {
		request.ReplyTo = question.ID
	}
	if _, err := msg.DecodeSendRequest(msg.EncodeSendRequest(&request)); err != nil {
		return result(msg.OutcomeInvalid)
	}
	var pin *messageSimpleReplyIntent
	var outcome msg.Outcome
	var pinErr error
	owned, err := r.host.directory.withNativeMessageOwner(r.ctx, r.call, instance, sourceContext, nil, func(*nativeInbox) error {
		pin, outcome, pinErr = store.pinSimpleReply(r.ctx, key, question, instance, &request)
		return nil
	})
	if err != nil {
		messageRefused("reply", "chat_owner", msg.OutcomeUnknown, err)
		return result(msg.OutcomeUnknown)
	}
	if !owned {
		return result(msg.OutcomeForbidden)
	}
	if pin == nil && outcome == msg.OutcomeUnknown {
		messageRefused("reply", "reply_pin", outcome, pinErr)
	}
	if pin == nil {
		out, _ := result(outcome)
		if outcome == msg.OutcomeForbidden {
			// The replier learns at once that the asker no longer waits.
			out.Reason = "question_closed"
		}
		return out, nil
	}
	// The reply's intent is pinned: its send finishes even when the caller
	// leaves now, or the question stays fenced by a reply never sent.
	r, finished := r.finishing()
	defer finished()
	if request.PeerKey != "" {
		return r.sendPairedMessageWithReceipt(instance, sourceContext, request, true, pin.Instance != instance), nil
	}
	if receipt, found := store.lookupReceipt(r.ctx, actor, request); found {
		return r.projectSendReceipt(receipt), nil
	}
	if pin.Instance != instance {
		messageRefused("reply", "pinned_by_other_occurrence", msg.OutcomeUnknown, nil)
		return result(msg.OutcomeUnknown)
	}
	if err := store.at("simple_reply_pinned"); err != nil {
		messageRefused("reply", "simple_reply_pinned", msg.OutcomeUnknown, err)
		return result(msg.OutcomeUnknown)
	}
	return r.Send(instance, sourceContext, request)
}

// replyToNote answers a note addressed to this chat (S5 ruling 2026-11-22: a
// turn a peer's note started replies in that thread). The answer is a note to
// the sender's chat, threaded to the note: it carries the note's ID as
// reply_to and its thread ID. A note has no task state, so nothing is pinned
// or completed; the derived idempotency key makes the same body one message.
// A paired PC's note is answered with a paired note to its chat, which
// carries no local thread.
func (r *messagesReceiver) replyToNote(actor messageActor, instance, sourceContext, body string, note *messageRecord, original *msg.SendRequest, info applicationAgentAdmission) (msg.SendResult, error) {
	request := msg.SendRequest{To: "app:" + note.Actor.Application, Context: note.Actor.returnContext(), Kind: msg.KindNote,
		Subject: messageReplySubject(original.Subject), Body: body, IdempotencyKey: simpleReplyKey(actor, instance, note.ID, body),
		ExpiresUnixMs: messageNoteReplyExpiry(note)}
	if remote := note.Actor.Remote; remote != nil {
		if remote.ReceiverKey != info.Image.Key {
			return msg.SendResult{Outcome: msg.OutcomeForbidden}, nil
		}
		request.PeerKey = remote.PeerKey
		return r.sendPairedMessage(instance, sourceContext, request), nil
	}
	request.ReplyTo = note.ID
	return r.Send(instance, sourceContext, request)
}

// noteReplyThread checks the parent of a reply that asks for no answer.
// It must belong to this chat and return to its exact sender chat. It
// returns the note's thread ID and the note itself with sent, or the refusal
// outcome.
func (r *messagesReceiver) noteReplyThread(actor messageActor, sourceContext string, request msg.SendRequest, receiver applicationAgentImage) (string, messagePointer, msg.Outcome) {
	if request.Kind != msg.KindNote {
		return "", messagePointer{}, msg.OutcomeInvalid
	}
	note, noteKey, err := r.host.messages.readByID(r.ctx, request.ReplyTo)
	if err != nil {
		messageRefused("send", "note_read", msg.OutcomeUnavailable, err)
		return "", messagePointer{}, msg.OutcomeUnavailable
	}
	if note == nil || note.Actor.Remote != nil || note.Actor.Account != actor.Account {
		return "", messagePointer{}, msg.OutcomeForbidden
	}
	if addressed, err := r.host.messages.inboxProgramCounts(r.ctx, actor.Account, actor.Program, sourceContext, note.Receiver); err != nil {
		messageRefused("send", "note_programs", msg.OutcomeUnavailable, err)
		return "", messagePointer{}, msg.OutcomeUnavailable
	} else if !addressed {
		return "", messagePointer{}, msg.OutcomeForbidden
	}
	original, err := decodeRetainedMessageRequest(note.Spec)
	if err != nil {
		messageRefused("send", "note_decode", msg.OutcomeUnavailable, err)
		return "", messagePointer{}, msg.OutcomeUnavailable
	}
	if (original.Kind != msg.KindNote && original.Kind != msg.KindReply) || original.Context != sourceContext || request.To != "app:"+note.Actor.Application ||
		request.Context != note.Actor.returnContext() || !oasetup.SamePrograms(receiver.Program, note.Actor.Program) {
		return "", messagePointer{}, msg.OutcomeForbidden
	}
	return note.ContextID, messagePointer{Key: noteKey, Token: note.Token}, msg.OutcomeSent
}

// messageNoteReplyExpiry keeps a reply to a note for the sender as a reply to
// a question waits for its asker: until the note's own expiry or 24 hours
// after its acceptance, whichever is later, within the seven-day lifetime. It
// reads only the note, so a retried reply carries the same request.
func messageNoteReplyExpiry(note *messageRecord) int64 {
	return min(max(note.ExpiresUnixMs, note.AcceptedAt+messageReplyGrace.Milliseconds()), note.AcceptedAt+messageSendLifetimeMs)
}

// The question can expire before its accepted reply. Use its retained route
// and request pin only to recover a matching live local reply receipt.
func (r *messagesReceiver) reconcileExpiredSimpleReply(actor messageActor, instance, sourceContext, body, key string, question *messageRecord) msg.SendResult {
	store := r.host.messages
	out := msg.SendResult{Outcome: msg.OutcomeForbidden}
	owned, err := r.host.directory.withNativeMessageOwner(r.ctx, r.call, instance, sourceContext, nil, func(*nativeInbox) error {
		raw, err := cas.ReadLimitContext(r.ctx, store.statePath(key, question.Token), messageStateLimit)
		if err != nil || raw == nil {
			return err
		}
		var state messageState
		if err := messageStoredJSON(raw, &state); err != nil {
			return err
		}
		route, pin := state.Acceptance, state.SimpleReply
		if state.Profile != "messages-state@1" || state.Token != question.Token || !acceptedMessageRouteValid(route, key, question.Token) ||
			route.ID != question.ID || route.Kind != msg.KindQuestion || route.Actor.Remote != nil ||
			route.Actor.Account != actor.Account || route.ExpiresUnixMs != question.ExpiresUnixMs ||
			route.Context != sourceContext || !validSimpleReplyPin(pin) {
			return nil
		}
		if answerer, err := store.inboxProgramCounts(r.ctx, actor.Account, actor.Program, sourceContext, route.Receiver); err != nil {
			return err
		} else if !answerer {
			return nil
		}
		replyKey := store.key(actor, pin.IdempotencyKey)
		reply, err := store.readRecord(r.ctx, replyKey)
		if err != nil || reply == nil || reply.Profile != "messages-record@1" || reply.ExpiresUnixMs <= store.now().UnixMilli() {
			return err
		}
		request, err := decodeRetainedMessageRequest(reply.Spec)
		if err != nil {
			return err
		}
		if request.Kind != msg.KindReply || request.ReplyTo != question.ID || reply.TargetKey != key || reply.TargetToken != question.Token ||
			!messageRequestDigestMatches(pin.Fingerprint, reply.Spec) || !messageSame(reply, actor, reply.Spec) {
			return nil
		}
		if request.Body != body {
			out.Outcome = msg.OutcomeConflict
		} else {
			out = messageReceipt(reply)
		}
		return nil
	})
	if err != nil {
		messageRefused("reply", "expired_question_receipt", msg.OutcomeUnknown, err)
		return msg.SendResult{Outcome: msg.OutcomeUnknown}
	}
	if !owned {
		return msg.SendResult{Outcome: msg.OutcomeForbidden}
	}
	return r.projectSendReceipt(out)
}

func validSimpleReplyPin(pin *messageSimpleReplyIntent) bool {
	return pin != nil && oasetup.AgentHex(pin.Fingerprint, 32) && len(pin.IdempotencyKey) == 70 &&
		pin.IdempotencyKey[:6] == "reply-" && oasetup.AgentHex(pin.IdempotencyKey[6:], 32) &&
		len(pin.Instance) >= 1 && len(pin.Instance) <= 128
}
