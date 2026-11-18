package gateway

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/wakeblocked"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// Owner, R20c 2026-11-10: an agent called oa_messages_prepare twice and never
// sent; told to continue, it copied send_arguments without answer_by_unix_ms.
// The one-call form runs the same native Prepare and passes its exact request
// to Send, on this connection and under this tool call's admission. Prepare's
// refusals, permission steps and choices come back unchanged with nothing sent.

// messagesSendPending keeps, for this connection only, the exact prepared
// request of each one-call Send whose outcome was uncertain. The same one-call
// Send again reconciles with those identical arguments, and the runtime's
// idempotency key answers with the original outcome; it never prepares a
// second request with a new key.
type messagesSendPending struct {
	mu    sync.Mutex
	names AgentNames
	rows  map[string]MessagesSendInput
}

func newMessagesSendPending(names AgentNames) *messagesSendPending {
	return &messagesSendPending{names: names, rows: map[string]MessagesSendInput{}}
}

func (p *messagesSendPending) key(in MessagesSendInput) string {
	key, _ := json.Marshal([]string{ReceiverName(p.names, in.Receiver), in.Context, in.Kind, in.Subject, in.Body})
	return string(key)
}

func (p *messagesSendPending) take(in MessagesSendInput, now time.Time) (MessagesSendInput, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	key := p.key(in)
	args, ok := p.rows[key]
	if ok && args.ExpiresUnixMs <= now.UnixMilli() {
		delete(p.rows, key)
		return MessagesSendInput{}, false
	}
	return args, ok
}

func (p *messagesSendPending) settle(in, args MessagesSendInput, out wire.SendResult) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if messageSendUncertain(out) {
		p.rows[p.key(in)] = args
		return
	}
	delete(p.rows, p.key(in))
}

// messageSendUncertain names a Send outcome that does not prove absence of
// acceptance.
func messageSendUncertain(out wire.SendResult) bool {
	return out.Outcome == wire.OutcomeUnknown || out.Outcome == wire.OutcomeUnavailable
}

// The one plain next step of each receiver_form refusal, after the field it
// names (architect ruling 2026-11-28, 7).
const (
	receiverFormReply    = "Nothing was sent. Answer a question with oa_messages_reply, passing its message_id and body."
	receiverFormWithdraw = "Nothing was sent. Add the context the question was sent to, then call oa_messages_send again with receiver, context and withdraw."
	receiverFormPaired   = "Nothing was sent. Call oa_messages_prepare for the paired machine's receiver and pass its send_arguments without receiver."
	receiverFormTo       = "Nothing was sent. Leave out to, or make it name the same agent as receiver, and call oa_messages_send again."
)

// receiverFormRefusal answers a receiver send whose field asks for a reply,
// a paired peer, a withdrawal without its chat or a different receiver. The
// step names that field, then what the caller does next. The reason stays
// receiver_form, one of the closed set hosts match.
func receiverFormRefusal(field, step string) *mcp.CallToolResult {
	out := wire.SendResult{Outcome: wire.OutcomeInvalid, Reason: "receiver_form"}
	r := messageEncodedContent(wire.EncodeSendResult(&out))
	lead := field + " is not allowed with receiver. "
	if field == "context" {
		lead = "withdraw needs context with receiver. "
	}
	r.Content = append(r.Content, assistantText(lead+step))
	return r
}

// receiverLifetimeRefusal answers an expires_unix_ms outside the send bound.
func receiverLifetimeRefusal() *mcp.CallToolResult {
	out := wire.SendResult{Outcome: wire.OutcomeInvalid, Reason: "lifetime"}
	r := messageEncodedContent(wire.EncodeSendResult(&out))
	r.Content = append(r.Content, assistantText("Nothing was sent. Set expires_unix_ms from 1 second to 7 days ahead, or leave it out for 24 hours, and call oa_messages_send again."))
	return r
}

// messagesSendLifetime is the furthest expiry Send accepts.
const messagesSendLifetime = 7 * 24 * time.Hour

// receiverWithdraw builds the withdrawal of an earlier question by receiver
// and context (2026-11-22: withdraw with receiver app:<name> and context
// answered receiver_form). The native service checks that this chat
// sent that question to that receiver and chat. A retry with the same
// arguments reuses the same idempotency key.
func receiverWithdraw(names AgentNames, in MessagesSendInput, now time.Time) MessagesSendInput {
	key := in.IdempotencyKey
	if key == "" || len(key) > 128 {
		key = "withdraw:" + in.Withdraw
		if len(key) > 128 {
			key = key[:128]
		}
	}
	expires := in.ExpiresUnixMs
	if expires <= now.UnixMilli() {
		expires = now.Add(time.Hour).UnixMilli()
	}
	return MessagesSendInput{To: ReceiverResource(names, in.Receiver), Context: in.Context, Kind: "note", Subject: in.Subject, Body: in.Body, IdempotencyKey: key, ExpiresUnixMs: expires, Withdraw: in.Withdraw, NotifyDelivered: in.NotifyDelivered, Urgent: in.Urgent}
}

// receiverNamesSame reports a to field that names the receiver the
// one-call form prepared: its receiver name or the prepared app:<name>.
func receiverNamesSame(names AgentNames, to, receiver, prepared string) bool {
	// A word is compared as the catalogue translates it, and a prepared
	// receiver also by its title.
	name := func(label string) string {
		return strings.TrimPrefix(integrations.ReceiverOf(strings.TrimSpace(label)), "app:")
	}
	if to == "" || strings.EqualFold(name(to), name(receiver)) || strings.EqualFold(name(to), name(prepared)) {
		return true
	}
	return prepared != "" && strings.EqualFold(strings.TrimSpace(to), AgentTitle(names, prepared))
}

// adoptCallerFields keeps the prepared-form fields a model fills in beside
// receiver (2026-11-19: an agent's title and its app:<name> were refused
// with receiver_form). The caller's idempotency key makes a retry of the
// same message idempotent. The caller's expiry, 1 second to 7 days ahead,
// replaces the prepared one, longer or shorter (architect ruling 2026-11-28,
// 7), and a question's answer-by stays within it. An earlier answer-by
// narrows the request. Anything else keeps the prepared value.
func adoptCallerFields(args *MessagesSendInput, in MessagesSendInput, now time.Time) {
	if in.IdempotencyKey != "" && len(in.IdempotencyKey) <= 128 {
		args.IdempotencyKey = in.IdempotencyKey
	}
	if receiverExpiryValid(in.ExpiresUnixMs, now) {
		args.ExpiresUnixMs = in.ExpiresUnixMs
		if args.AnswerByUnixMs > args.ExpiresUnixMs {
			args.AnswerByUnixMs = args.ExpiresUnixMs
		}
	}
	if args.Kind == "question" && in.AnswerByUnixMs > now.UnixMilli() && in.AnswerByUnixMs <= args.ExpiresUnixMs && (args.AnswerByUnixMs == 0 || in.AnswerByUnixMs < args.AnswerByUnixMs) {
		args.AnswerByUnixMs = in.AnswerByUnixMs
	}
}

// receiverExpiryValid is a caller expiry the one-call form adopts.
func receiverExpiryValid(expires int64, now time.Time) bool {
	return expires >= now.Add(time.Second).UnixMilli() && expires <= now.Add(messagesSendLifetime).UnixMilli()
}

// keylessPreparedForm is a local send that names to and no idempotency_key
// and is no reply. The key serves only the caller's retries, so the one-call
// form prepares it and mints one; the same arguments again on this
// connection reconcile an uncertain outcome as they do for receiver.
func keylessPreparedForm(in MessagesSendInput) bool {
	return in.Receiver == "" && in.To != "" && in.IdempotencyKey == "" && in.Kind != "reply" && in.ReplyTo == "" && in.PeerKey == "" && in.ReplyReference == nil && in.WithdrawReference == nil
}

func sendByReceiver(ctx context.Context, b MessagesBackend, in MessagesSendInput, pending *messagesSendPending) (*mcp.CallToolResult, error) {
	names := pending.names
	switch {
	case in.ReplyTo != "":
		return receiverFormRefusal("reply_to", receiverFormReply), nil
	case in.ReplyReference != nil:
		return receiverFormRefusal("reply_reference", receiverFormReply), nil
	case in.Kind == "reply":
		return receiverFormRefusal("kind reply", receiverFormReply), nil
	case in.PeerKey != "":
		return receiverFormRefusal("peer_key", receiverFormPaired), nil
	case in.WithdrawReference != nil:
		return receiverFormRefusal("withdraw_reference", receiverFormPaired), nil
	case in.Withdraw != "" && in.Context == "":
		return receiverFormRefusal("context", receiverFormWithdraw), nil
	case in.Withdraw != "":
		// The word is resolved once; the withdrawal and the to check use
		// the resolved name.
		in.Receiver = "app:" + ResolvedReceiver(ctx, b, in.Receiver)
		if !receiverNamesSame(names, in.To, in.Receiver, "") {
			return receiverFormRefusal("to", receiverFormTo), nil
		}
		args := receiverWithdraw(names, in, time.Now())
		out, err := b.MessagesSend(ctx, args)
		if err != nil {
			return nil, err
		}
		return sendUrgentContent(ctx, b, names, out, args), nil
	}
	now := time.Now()
	args, reconcile := pending.take(in, now)
	if !reconcile && in.ExpiresUnixMs != 0 && !receiverExpiryValid(in.ExpiresUnixMs, now) {
		return receiverLifetimeRefusal(), nil
	}
	var prepared MessagesPrepareOutput
	if !reconcile {
		native, ok := b.(MessagesPrepareBackend)
		if !ok {
			out := wire.SendResult{Outcome: wire.OutcomeUnavailable, Reason: "prepare_unavailable"}
			return messageEncodedContent(wire.EncodeSendResult(&out)), nil
		}
		var err error
		prepared, err = native.MessagesPrepare(ctx, MessagesPrepareInput{Receiver: in.Receiver, Context: in.Context, Kind: in.Kind, Subject: in.Subject, Body: in.Body})
		if err != nil {
			return nil, err
		}
		if held, ok := heldSendArguments(in, prepared, now); ok {
			if !receiverNamesSame(names, in.To, in.Receiver, held.To) {
				return receiverFormRefusal("to", receiverFormTo), nil
			}
			out, err := b.MessagesSend(ctx, held)
			if err != nil {
				return nil, err
			}
			pending.settle(in, held, out)
			return sendUrgentContent(ctx, b, names, out, held), nil
		}
		if prepared.Outcome != "prepared" || prepared.SendArguments == nil {
			prepared.Next = "Nothing was sent. Follow guidance; when it is resolved, call oa_messages_send again with the same receiver and body, and the same idempotency_key if you passed one."
			if (prepared.Outcome == "ambiguous_receiver" || prepared.Outcome == "chat_required") && len(prepared.Choices) != 0 {
				prepared.Next = "Nothing was sent. Call oa_messages_send again with the same receiver, body and kind plus the chosen choice's context."
			}
			raw, err := json.Marshal(prepared)
			if err != nil {
				return nil, err
			}
			return othersTextContent(othersTextNotice, "", raw)
		}
		args = *prepared.SendArguments
		args.NotifyDelivered, args.Urgent = in.NotifyDelivered, in.Urgent
		if !receiverNamesSame(names, in.To, in.Receiver, args.To) {
			return receiverFormRefusal("to", receiverFormTo), nil
		}
		adoptCallerFields(&args, in, now)
	}
	out, err := b.MessagesSend(ctx, args)
	if err != nil {
		return nil, err
	}
	pending.settle(in, args, out)
	return sendUrgentContent(ctx, b, names, out, args), nil
}

// heldSendArguments is the request a send to a named chat makes while the
// person has not allowed messaging its program. The runtime holds the
// message, asks the person, and tells this chat when it is delivered or not.
// The receiver is the program Prepare resolved. A send that names no chat
// keeps Prepare's answer.
func heldSendArguments(in MessagesSendInput, prepared MessagesPrepareOutput, now time.Time) (MessagesSendInput, bool) {
	program, ok := strings.CutPrefix(prepared.Reason, "access:")
	if prepared.Outcome != "forbidden" || !ok || program == "" || in.Context == "" {
		return MessagesSendInput{}, false
	}
	kind := in.Kind
	if kind == "" {
		kind = "question"
	}
	if kind != "question" && kind != "note" {
		return MessagesSendInput{}, false
	}
	key := in.IdempotencyKey
	if key == "" || len(key) > 128 {
		raw := make([]byte, 16)
		if _, err := rand.Read(raw); err != nil {
			return MessagesSendInput{}, false
		}
		key = hex.EncodeToString(raw)
	}
	args := MessagesSendInput{To: "app:" + program, Context: in.Context, Kind: kind, Subject: in.Subject, Body: in.Body, IdempotencyKey: key, ExpiresUnixMs: now.Add(24 * time.Hour).UnixMilli(), NotifyDelivered: in.NotifyDelivered, Urgent: in.Urgent}
	if kind == "question" {
		args.AnswerByUnixMs = args.ExpiresUnixMs
	}
	adoptCallerFields(&args, in, now)
	return args, true
}

// SendUncertainLead opens the step sendResultContent adds to exactly the Send
// results kept for reconciliation. The agent handover recognises uncertain
// Sends by it; a Prepare refusal says unavailable too but sent nothing.
const SendUncertainLead = "The send may or may not have been accepted"

// sendResultContent is the generated Send result, with one plain next step
// when its outcome is uncertain: the same arguments again on this connection,
// unless OpenAbstractions reconnected or the connection closed since.
func sendResultContent(names AgentNames, out wire.SendResult, args MessagesSendInput) *mcp.CallToolResult {
	title := ""
	if _, ok := names.AgentTitle(strings.TrimPrefix(ReceiverName(names, args.To), "app:")); ok {
		title = AgentTitleText(names, args.To)
	}
	r := messageReceiptContent(out)
	if out.Outcome == wire.OutcomeSent {
		if out.ChatTitle != "" {
			title = strconv.Quote(out.ChatTitle)
		}
		switch {
		case out.AwaitingPermission:
			r.Content = append(r.Content, assistantText(heldText(names, args.To)))
		case out.WakeBlocked != nil && (*out.WakeBlocked == wire.WakeBlockedAppClosed || *out.WakeBlocked == wire.WakeBlockedHopLimit):
			app := title
			if app == "" {
				app = "The app"
			}
			if *out.WakeBlocked == wire.WakeBlockedHopLimit {
				r.Content = append(r.Content, assistantText(wakeblocked.HopLimitForSender(app)))
			} else {
				r.Content = append(r.Content, assistantText(wakeblocked.AppClosedForSender(app)))
			}
		case out.WakeBlocked != nil:
			r.Content = append(r.Content, assistantText(nextTurnText(title)+" "+wakeblocked.Sentence(*out.WakeBlocked, integrationTitle(names, ReceiverName(names, args.To)))))
		default:
			r.Content = append(r.Content, assistantText(sentText(title)))
		}
		if formerReason(out.Reason) == "receiver_not_connected" {
			r.Content = append(r.Content, assistantText(notConnectedText(AgentTitleText(names, ReceiverName(names, args.To)), args.ExpiresUnixMs)))
		} else if text := notLiveText(title, out.Reason); text != "" {
			r.Content = append(r.Content, assistantText(text+" OA tells you if it expires unread."))
		}
	}
	if out.Outcome == wire.OutcomeForbidden && out.Reason != "loop" && out.Refusal == nil {
		r.Content = append(r.Content, assistantText(MessageForbiddenGuidance(title, out.Reason)))
	}
	if out.Outcome == wire.OutcomeInvalid && out.Reason != "" {
		r.Content = append(r.Content, assistantText("Nothing was sent. Correct the field the reason names and call oa_messages_send again, or call it with receiver, body and any context you chose."))
	}
	if !messageSendUncertain(out) {
		return r
	}
	next := SendUncertainLead + "; this is not a failure to report yet. Call oa_messages_send again on this connection with the same arguments"
	if args.Receiver == "" {
		if exact, err := json.Marshal(args); err == nil {
			next += " exactly: " + string(exact)
		}
	}
	next += ". On this same connection OA answers with the original outcome and delivers the message at most once. If OpenAbstractions reconnected or this connection closed since, do not send again; tell the person the outcome is not known. Do not prepare again. If it stays uncertain, tell the person the outcome is not known yet."
	r.Content = append(r.Content, assistantText(next))
	return r
}

func messageReceiptContent(out wire.SendResult) *mcp.CallToolResult {
	r := messageEncodedContent(wire.EncodeSendResult(&out))
	if out.Outcome == wire.OutcomeForbidden && out.Reason == "loop" {
		count := "too many"
		if out.LoopReplies > 0 {
			count = strconv.FormatInt(out.LoopReplies, 10)
		}
		r.Content = append(r.Content, assistantText("This conversation has gone "+count+" replies without a question. Send a new message if there is new work."))
	}
	if out.Outcome == wire.OutcomeSent && out.ChatTitle != "" {
		r.Content = append(r.Content, assistantText("Tell the person the chat title the result names: "+strconv.Quote(out.ChatTitle)+"."))
	}
	return r
}

// nextTurnText tells the sender when the message is read. Every known chat
// sees it at its next turn, open or closed, so no receipt reason changes this sentence.
func nextTurnText(receiver string) string {
	if receiver == "" {
		receiver = "The receiving chat"
	}
	return receiver + " sees it at its next turn."
}

// sentText tells the sender to carry on: the reply arrives by itself.
func sentText(receiver string) string {
	if receiver == "" {
		receiver = "the receiving chat"
	}
	return "Sent to " + receiver + ". Continue; its reply comes to this chat by itself."
}

// heldText tells the sender its message waits for the person's answer.
func heldText(names AgentNames, to string) string {
	program := AgentTitleText(names, to)
	if program == "" {
		program = "that agent app"
	}
	return "Held until the person allows messaging " + program + "; OA asked in a popup. Continue; OA tells this chat when it is delivered or not. Tell the person to answer the OpenAbstractions popup."
}

func assistantText(text string) *mcp.TextContent {
	return &mcp.TextContent{Text: text, Annotations: &mcp.Annotations{Audience: []mcp.Role{"assistant"}}}
}

// notLiveText tells the sender, in plain words, that no connector of the
// receiving chat runs now. It says only what is known at the send: the
// message is kept whether or not OpenAbstractions may wake the chat later.
func notLiveText(receiver, reason string) string {
	if receiver == "" {
		receiver = "The receiving chat"
	}
	switch formerReason(reason) {
	case "receiver_closed":
		return "The receiving app is closed; the message waits until it opens."
	case "receiver_lapsed", "receiver_withdrawn":
		return receiver + " has no open connection to OpenAbstractions right now. The message is kept, and the chat reads it when it is open again."
	}
	return ""
}

// notConnectedText tells the sender that the receiving agent app has no
// connection now, until when its message waits, and that it arrives at the
// app's next connection. app is the app's title as AgentTitleText gives it.
func notConnectedText(app string, expiresUnixMs int64) string {
	lead, later := app, app
	if app == "" {
		lead, later = "The receiving app", "it"
	}
	until := time.UnixMilli(expiresUnixMs).UTC().Format("2006-01-02 15:04 UTC")
	return lead + " has no connection to OpenAbstractions now. The message waits until " + until + " and arrives when " + later + " next connects."
}

// formerReason reads a reason word an older runtime answers by its current
// word: "<name>_closed" for an app the integration catalogue lists is
// receiver_closed, and every other word keeps its meaning. Remove it when
// updates from 0.9.0 end.
func formerReason(reason string) string {
	if name, ok := strings.CutSuffix(reason, "_closed"); ok && name != "" {
		if _, listed := integrations.Named(name); listed {
			return "receiver_closed"
		}
	}
	return reason
}

// integrationTitle names the integration behind a receiving app as the
// person knows it, quoted: a titled agent's title, followed by "integration"
// unless the title ends with that word, otherwise the app's own name.
func integrationTitle(names AgentNames, app string) string {
	app = strings.TrimPrefix(app, "app:")
	title, ok := names.AgentTitle(app)
	if !ok {
		return QuotedLabel(app)
	}
	quoted := AgentTitleText(names, app)
	if quoted == "" {
		return ""
	}
	const word = " integration"
	if trimmed := strings.TrimSpace(title); len(trimmed) >= len(word) && strings.EqualFold(trimmed[len(trimmed)-len(word):], word) {
		return quoted
	}
	return quoted + word
}
