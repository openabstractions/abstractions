package agentconn

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log"
	"slices"
	"strings"
	"time"

	appmodel "github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	rightswire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
)

// S5 architect ruling 2026-11-22 (decisions/RULING-2026-11-22-S5-reply-only.md):
// a turn OA starts in a chat because another agent's message arrived is a
// reply-only turn until the person allows more. This connection enforces it
// on OA's own tools. Host pieces that see their hosts' tools also enforce it
// there; for an agent whose host piece does not, this is the only enforcement.
//
// The mark starts when this inbox's wake is reserved for a pointer, when a
// read confirms a wake key, or, for a host without an adapter key, when a body read happens while a
// queued pointer is still held. It ends with the host adapter's keyed turn
// signal ("ended" or "person") or after gateway.ReplyOnlyLease. A model cannot end
// it: the turn signal needs the adapter key, and a keyless host registers none.

// replyOnlyHostTools are the host adapters' lifecycle tools a reply-only turn
// keeps beside OA's own (gateway.ReplyOnlyKeeps), with the earlier names of
// the connection's lifecycle tools (formerStartOf).
var replyOnlyHostTools = map[string]bool{ToolChatStart: true, ToolChatEnd: true}

const replyOnlyEarlierMessage = "This turn can't answer that earlier message. Send a new message to a chat whose message this turn has read, or call oa_messages_request_full_tools to ask the person."
const approvalTurnRefusal = "OpenAbstractions started this turn for another app's approval. Only oa_asks_list_action_approvals and oa_asks_answer_action_approval work in it; end the turn after answering."

// replyOnlyApprovalRefusal answers an approval tool in a turn another
// agent's message started. Every host piece gives the same words.
const replyOnlyApprovalRefusal = "This chat can't answer questions after a message from another agent. The question stays open for you."

// turnBackend is the backend that owns this connection's chat inbox and so
// its mark: the chat receiver when one is bound.
func (b *messagesBackend) turnBackend() *messagesBackend {
	b.chatMu.Lock()
	defer b.chatMu.Unlock()
	if b.requireChat && b.chatReceiver != nil {
		return b.chatReceiver
	}
	return b
}

// fullTools reports whether the person allowed full tool use for every
// sender of the marked turn: this receiving program's own rule
// application.message_full_tools on app:<sender>, or the person's answer
// for every chat of that sender the turn read (the S5 promotion, kept per
// thread by OA). Any failure is reply-only.
func (b *messagesBackend) fullTools(ctx context.Context, senders []string) bool {
	allowed, _ := b.checkFullTools(ctx, senders)
	return allowed
}

// checkFullTools is fullTools with a second result: false when no sender is
// known to lack the person's Allow and a lookup for some sender failed, so
// the answer is unknown rather than withdrawn.
func (b *messagesBackend) checkFullTools(ctx context.Context, senders []string) (allowed, checked bool) {
	if len(senders) == 0 {
		return false, true
	}
	call, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	checked = true
	for _, sender := range senders {
		// A paired computer's sender has no local rule: never full use.
		if strings.HasPrefix(sender, gateway.ReplyOnlyRemote) {
			return false, true
		}
		ruleKnown := true
		if b.decideFullTools != nil {
			decision, err := b.decideFullTools(call, "app:"+sender)
			if err == nil && decision.Outcome == rightswire.DecisionOutcomePermitted {
				continue
			}
			ruleKnown = err == nil
		}
		full, known := b.conversationFullTools(call, sender)
		if full {
			continue
		}
		// This sender has neither the rule nor the conversation's Allow.
		if known && ruleKnown {
			return false, true
		}
		checked = false
	}
	return checked, checked
}

// nativeFullTools is the runtime's Messages.RequestFullTools.
type nativeFullTools interface {
	RequestFullTools(string, string, wire.FullToolsRequest) (wire.FullToolsResult, error)
}

// conversationFullTools reports the person's Allow for every chat of sender
// the turn read; a sender with no chat read has none. known is false when
// the runtime could not be asked.
func (b *messagesBackend) conversationFullTools(ctx context.Context, sender string) (full, known bool) {
	chats := b.replyOnly.SenderChats(sender)
	if len(chats) == 0 {
		return false, true
	}
	if b.native == nil {
		return false, false
	}
	c, err := b.native(ctx)
	if err != nil {
		return false, false
	}
	native, ok := c.(nativeFullTools)
	if !ok {
		return false, true
	}
	for _, chat := range chats {
		out, err := native.RequestFullTools(b.inboxInstance(), b.contextName, wire.FullToolsRequest{Sender: "app:" + sender, SenderContext: chat})
		if err != nil {
			return false, false
		}
		if out.Outcome != wire.FullToolsOutcomeAllowed {
			return false, true
		}
	}
	return true, true
}

// MessagesRequestFullTools asks the person, through OA's person-only popup,
// to let this reply-only turn's senders use all of this agent's tools in
// each thread the turn read (S5 promotion). It reports the answer that
// stands; a repeat call checks it again.
func (b *messagesBackend) MessagesRequestFullTools(ctx context.Context) (gateway.MessagesFullToolsOutput, error) {
	t := b.turnBackend()
	senders, version, ok := t.replyOnly.VersionedState()
	if !ok {
		if t.replyOnly.Lost() {
			return gateway.MessagesFullToolsOutput{Outcome: "read_first"}, nil
		}
		return gateway.MessagesFullToolsOutput{Outcome: "not_reply_only"}, nil
	}
	unavailable := gateway.MessagesFullToolsOutput{Outcome: "unavailable"}
	if t.fullTools(ctx, senders) {
		if t.replyOnly.Current(version) {
			return gateway.MessagesFullToolsOutput{Outcome: "allowed"}, nil
		}
		return unavailable, nil
	}
	if t.native == nil || !t.replyOnly.Current(version) {
		return unavailable, nil
	}
	c, err := t.native(ctx)
	if err != nil {
		return gateway.MessagesFullToolsOutput{Outcome: "unavailable"}, nil
	}
	native, ok := c.(nativeFullTools)
	if !ok {
		return gateway.MessagesFullToolsOutput{Outcome: "unavailable"}, nil
	}
	// One question per call: the first chat with no Allow. A sender the
	// person's pair rule already allows asks nothing (security review
	// 2026-11-28, follow-up 1).
	for _, sender := range senders {
		if strings.HasPrefix(sender, gateway.ReplyOnlyRemote) {
			// A paired computer's sender is never promoted (S5 review).
			return gateway.MessagesFullToolsOutput{Outcome: "unavailable"}, nil
		}
		if t.decideFullTools != nil {
			if decision, err := t.decideFullTools(ctx, "app:"+sender); err == nil && decision.Outcome == rightswire.DecisionOutcomePermitted {
				continue
			}
		}
		chats := t.replyOnly.SenderChats(sender)
		if len(chats) == 0 {
			return gateway.MessagesFullToolsOutput{Outcome: "read_first"}, nil
		}
		slices.Sort(chats)
		for _, chat := range chats {
			if !t.replyOnly.Current(version) {
				return unavailable, nil
			}
			out, err := native.RequestFullTools(t.inboxInstance(), t.contextName, wire.FullToolsRequest{Sender: "app:" + sender, SenderContext: chat, Ask: true})
			switch {
			case err != nil:
				return gateway.MessagesFullToolsOutput{Outcome: "unavailable"}, nil
			case out.Outcome == wire.FullToolsOutcomeAllowed:
				continue
			case out.Outcome == wire.FullToolsOutcomePending:
				if out.Question != "" {
					digest := sha256.Sum256([]byte(out.Question))
					t.replyOnly.ExpectAnswer(version, hex.EncodeToString(digest[:16]), "app:"+sender, chat)
				}
				return gateway.MessagesFullToolsOutput{Outcome: "pending", Question: out.Question}, nil
			case out.Outcome == wire.FullToolsOutcomeNotAllowed:
				return gateway.MessagesFullToolsOutput{Outcome: "not_allowed"}, nil
			default:
				return gateway.MessagesFullToolsOutput{Outcome: "unavailable"}, nil
			}
		}
	}
	if t.fullTools(ctx, senders) && t.replyOnly.Current(version) {
		return gateway.MessagesFullToolsOutput{Outcome: "allowed"}, nil
	}
	return unavailable, nil
}

// peerFullTools is the watch result's live answer for a marked turn; nil
// when no mark is live.
func (b *messagesBackend) peerFullTools(ctx context.Context, includeSender bool) (*bool, string) {
	senders, version, ok := b.replyOnly.VersionedState()
	if !ok {
		return nil, ""
	}
	title := ""
	if includeSender {
		title = b.senderTitle(ctx, senders)
	}
	full := b.fullTools(ctx, senders)
	if !b.replyOnly.Current(version) {
		if !b.replyOnly.Active() {
			return nil, ""
		}
		full = false
		title = anotherAgent
	}
	return &full, title
}

// promptLimit answers a host step's prompt-id question: a step for a person's
// prompt is allowed; a marked wake prompt is allowed when full tool use holds,
// otherwise limited with the refusal and sender.
func (b *messagesBackend) promptLimit(ctx context.Context, promptID string) (*bool, string, string) {
	t := b.turnBackend()
	active, senders, version := t.replyOnly.PromptState(promptID)
	allowed := true
	if !active && t.replyOnly.IsFreePrompt(promptID) {
		// The wake brought no other agent's text: only a mark a later read
		// started limits its steps.
		senders, version, active = t.replyOnly.VersionedState()
		if !active {
			return &allowed, "", ""
		}
	}
	if !active {
		// The plugin asks only about wake prompts, so an unknown id is a
		// record OA lost: limit it and keep the record for request_full_tools.
		t.replyOnly.NoteLostPrompt(promptID)
		allowed = false
		return &allowed, "", "OpenAbstractions no longer has this wake prompt's record, so this turn stays limited. End your turn and tell the person."
	}
	title := t.senderTitle(ctx, senders)
	full, checked := t.checkFullTools(ctx, senders)
	if !checked && t.replyOnly.Current(version) {
		// Could not check: no answer, which the plugin treats like an outage.
		return nil, title, ""
	}
	allowed = full && t.replyOnly.Current(version)
	if allowed {
		return &allowed, title, ""
	}
	return &allowed, title, gateway.ReplyOnlyReason(title, true)
}

// PeerFullTools reports no live mark on body reads: adapter watches use
// peerFullTools directly.
func (b *messagesBackend) PeerFullTools(context.Context) *bool {
	return nil
}

// selfTitleText names this chat's own app in model-facing text by the title
// OA registered for it, as wakeSenderTitle vouches for it: the catalogue's
// title for its own helper as written, any other title quoted. A catalogue
// helper OA lists no title for reads by its catalogue title; any other app
// OA cannot vouch for reads "This app", never its internal name.
func (b *messagesBackend) selfTitleText(ctx context.Context) string {
	if b.Backend != nil {
		if page, err := b.Backend.Applications(ctx, gateway.ApplicationsInput{}); err == nil && page.Outcome == "page" {
			for _, app := range page.Applications {
				if app.Name != b.app() {
					continue
				}
				title := wakeSenderTitle(app)
				if title == "" {
					break
				}
				if catalogue, ok := (integrations.Names{}).AgentTitle(app.Name); ok && catalogue == title {
					return title
				}
				if quoted := gateway.QuotedLabel(title); quoted != "" {
					return quoted
				}
				break
			}
		}
	}
	if catalogue, ok := (integrations.Names{}).AgentTitle(b.app()); ok {
		return catalogue
	}
	return "This app"
}

// senderTitle names the turn's first sender in the refusal, as the ruling
// words it ("started by a message from <sender>"): the wake prompt's title
// when OA can vouch for it, else the agent's name from OA's own registration
// of the sender (its catalogue title or its registered application
// name). A paired computer's sender is named as one. Peer text never names it.
func (b *messagesBackend) senderTitle(ctx context.Context, senders []string) string {
	if len(senders) == 0 {
		return anotherAgent
	}
	if strings.HasPrefix(senders[0], gateway.ReplyOnlyRemote) {
		return "an agent on a paired computer"
	}
	if b.Backend != nil {
		call, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		if page, err := b.Backend.Applications(call, gateway.ApplicationsInput{}); err == nil && page.Outcome == "page" {
			for _, app := range page.Applications {
				if app.Name == senders[0] {
					if title := wakeSenderTitle(app); title != "" {
						return title
					}
				}
			}
		}
	}
	if title := gateway.AgentTitleText(b, senders[0]); title != "" {
		return title
	}
	return anotherAgent
}

// anotherAgent names a live mark's sender whose title can't be read; a live
// mark always names someone.
const anotherAgent = "another agent"

// ReplyOnlyRefusal is the gateway's check before any tool call: the
// refusal text for a call a reply-only turn may not make, or "". Three
// refused calls in a row write one warning to OA's log.
func (b *messagesBackend) ReplyOnlyRefusal(ctx context.Context, name string, arguments json.RawMessage) string {
	reason := b.replyOnlyRefusal(ctx, name, arguments)
	b.replyRefusalMu.Lock()
	if reason == "" {
		b.replyRefusalRow = 0
	} else {
		b.replyRefusalRow++
		if b.replyRefusalRow == 3 {
			log.Printf("messages: WARN reply-only refused three tool calls in a row in chat %s; the agent was told to end its turn and tell the person", b.contextName)
		}
	}
	b.replyRefusalMu.Unlock()
	return reason
}

// askFullTools raises the person's question for the refused call, as any
// first-use refusal does, and waits for the answer within the call's own
// deadline. It reports whether the call may go on.
func (b *messagesBackend) askFullTools(ctx context.Context, senders []string, version uint64) bool {
	asked, err := b.MessagesRequestFullTools(ctx)
	if err != nil || asked.Outcome != "pending" || asked.Question == "" {
		return asked.Outcome == "allowed"
	}
	if _, err := b.AwaitPermissionQuestions(ctx, []string{asked.Question}); err != nil {
		return false
	}
	return b.fullTools(ctx, senders) && b.replyOnly.Current(version)
}

func (b *messagesBackend) replyOnlyRefusal(ctx context.Context, name string, arguments json.RawMessage) string {
	t := b.turnBackend()
	if t.approvalTurn.Load() {
		if slices.Contains(gateway.ActionApprovalToolNames(), name) || replyOnlyHostTools[name] {
			return ""
		}
		return approvalTurnRefusal
	}
	senders, version, ok := t.replyOnly.VersionedState()
	if ok && slices.Contains(gateway.ActionApprovalToolNames(), name) {
		return replyOnlyApprovalRefusal
	}
	if !ok || gateway.ReplyOnlyKeeps(name) || replyOnlyHostTools[name] || formerStartOf(b.app(), name) {
		return ""
	}
	var replyID string
	switch name {
	case "oa_messages_reply":
		var in gateway.MessagesReplyInput
		if json.Unmarshal(arguments, &in) == nil {
			if t.replyOnly.CanReply(in.MessageID) {
				return ""
			}
			replyID = in.MessageID
		}
	case gateway.ToolApplicationsCall:
		if b.readOnlyCommand(ctx, arguments) {
			return ""
		}
	case gateway.ToolMessagesSend:
		var in gateway.MessagesSendInput
		if json.Unmarshal(arguments, &in) == nil {
			in.Receiver = b.resolvedReceiverWord(ctx, in.Receiver)
			if t.replyOnly.CanSendInThread(b, in) {
				return ""
			}
			replyID = in.ReplyTo
		}
	}
	if t.fullTools(ctx, senders) && t.replyOnly.Current(version) {
		return ""
	}
	if replyID != "" && !t.replyOnly.KnowsReply(replyID) {
		return replyOnlyEarlierMessage
	}
	if t.askFullTools(ctx, senders, version) {
		return ""
	}
	return gateway.ReplyOnlyReason(t.senderTitle(ctx, senders), !b.hostToolsOpen.Load() && !t.hostToolsOpen.Load())
}

// replyOnlySendRefusal is the backend's check of the exact chat a send goes
// to, once Prepare chose it: in a reply-only turn it must be a sender chat
// the turn read, unless the person allowed
// full use. It returns the refusal reason or "".
func (b *messagesBackend) replyOnlySendRefusal(ctx context.Context, in gateway.MessagesSendInput) string {
	t := b.turnBackend()
	senders, version, ok := t.replyOnly.VersionedState()
	if ok {
		in.Receiver = b.resolvedReceiverWord(ctx, in.Receiver)
	}
	if !ok || t.replyOnly.CanSendInThread(b, in) ||
		t.fullTools(ctx, senders) && t.replyOnly.Current(version) {
		return ""
	}
	return "reply_only_thread"
}

// readOnlyCommand reports a command call that only reads an open app: an
// app-model read tool, or a command the kept manifest classes read or
// reveal. A lookup that fails is not read-only.
func (b *messagesBackend) readOnlyCommand(ctx context.Context, arguments json.RawMessage) bool {
	var in struct {
		Application string `json:"application"`
		Instance    string `json:"instance"`
		Tool        string `json:"tool"`
	}
	if json.Unmarshal(arguments, &in) != nil || in.Application == "" || in.Tool == "" {
		return false
	}
	if gateway.ReplyOnlyReadsApp(in.Tool) {
		return true
	}
	call, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := b.ApplicationsCommands(call, appmodel.CommandsQuery{Application: in.Application, Instance: in.Instance})
	if err != nil || out.Answer == nil || out.Answer.Outcome != appmodel.ReadingOutcomePage {
		return false
	}
	for _, command := range out.Answer.Commands {
		if command.Name == in.Tool {
			return command.Class == appmodel.CommandClassRead || command.Class == appmodel.CommandClassReveal
		}
	}
	return false
}

// eligibleWakeHeaders are the message headers that make this inbox's wake, as
// wakeSender reads them.
func (b *messagesBackend) eligibleWakeHeaders(headers []wire.Header) []wire.Header {
	var eligible []wire.Header
	now := time.Now().UnixMilli()
	for _, h := range headers {
		// A delivery report is OA's notice about this chat's own message; it
		// names no sender of the turn.
		if h.Delivery != nil || h.To != "app:"+b.app() || h.Context != b.contextName || h.Refused || h.ExpiresUnixMs <= now {
			continue
		}
		wake := h.Kind == wire.KindReply || h.Kind == wire.KindNote || h.Kind == wire.KindQuestion && h.TaskState != nil && *h.TaskState == wire.TaskStateSubmitted && h.AnswerByUnixMs > now
		if _, ok := gateway.ReplyOnlySender(h.From, h.RemoteOrigin != nil); wake && ok {
			eligible = append(eligible, h)
		}
	}
	return eligible
}

// wakeSendersOf names the distinct senders in eligible wake headers.
func (b *messagesBackend) wakeSendersOf(headers []wire.Header) []string {
	var names []string
	for _, h := range headers {
		if name, ok := gateway.ReplyOnlySender(h.From, h.RemoteOrigin != nil); ok && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	return names
}

// eligibleWakeSenders are the application names whose messages make this
// inbox's wake, as wakeSender reads them.
func (b *messagesBackend) eligibleWakeSenders(headers []wire.Header) []string {
	return b.wakeSendersOf(b.eligibleWakeHeaders(headers))
}

// incomingMessages are a page's messages addressed to this inbox's own
// program: the peers' notes, questions and replies a turn reads.
func (b *messagesBackend) incomingMessages(messages []wire.Message) []wire.Message {
	var in []wire.Message
	for _, m := range messages {
		if m.Header.To == "app:"+b.app() {
			in = append(in, m)
		}
	}
	return in
}

// formerStartOf reports whether name is an earlier name of a lifecycle tool
// the connection of app serves.
func formerStartOf(app, name string) bool {
	former, ok := plugFormerName(app)
	return ok && slices.Contains(gateway.MessagesPlugFormerToolNames(former, ""), name)
}
