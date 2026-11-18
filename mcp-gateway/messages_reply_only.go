package main

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"time"

	appmodel "github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	rightswire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstractions/mcp-gateway/nativecli"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// S5 architect ruling 2026-11-22 (decisions/RULING-2026-11-22-S5-reply-only.md):
// a turn OA starts in a chat because another agent's message arrived is a
// reply-only turn until the person allows more. This connection enforces it
// on OA's own tools. The Claude Mod and the OpenCode plugin also enforce it
// on their hosts' tools; for Codex this is the only enforcement in 0.8.1.
//
// The mark starts when this inbox's wake is reserved for a pointer, when a
// read confirms a wake key, or, for Codex, when a body read happens while a
// queued pointer is still held. It ends with the host adapter's keyed turn
// signal ("ended" or "person") or after replyOnlyLease. A model cannot end
// it: the turn signal needs the adapter key, and Codex registers none.

// replyOnlyLease bounds a mark no turn signal ends: the wake ticket lease.
const replyOnlyLease = codexWakeLease

// replyOnlyReason is the refusal the ruling words.
func replyOnlyReason(sender string, codex bool) string {
	if sender == "" {
		sender = "another agent"
	}
	if codex {
		return "OpenAbstractions is limiting this chat after a message from " + sender + ". To do more, call oa_messages_request_full_tools to ask the person."
	}
	return "This turn was started by a message from " + sender + ". Ask the person to allow more for this conversation. Call oa_messages_request_full_tools to ask."
}

// replyOnlyAllowed are OA's tools a reply-only turn keeps: reading and
// replying in the thread, the host adapter's lifecycle, and the read-only
// tools (models, apps, app state, job status, OA's own API description).
// oa_messages_reply and oa_applications_command_call have their own checks.
var replyOnlyAllowed = map[string]bool{
	"oa_messages_wait":                true,
	"oa_messages_watch":               true,
	"oa_messages_inbox_open":          true,
	"oa_messages_inboxes_list":        true,
	"oa_claude_session_start":         true,
	"oa_claude_session_end":           true,
	gateway.ToolClaudeBackgroundWatch: true,
	"oa_models_list":                  true,
	"oa_applications_list":            true,
	"oa_applications_describe":        true,
	"oa_applications_commands_list":   true,
	"oa_applications_enrollment_read": true,
	"oa_api_describe":                 true,
	"oa_api_read":                     true,
	"oa_inference_job_status":         true,
	"oa_inference_job_diagnose":       true,
	"oa_jobs_follow":                  true,
	"oa_asks_watch":                   true,
	"oa_asks_list_answerable":         true,
	"oa_asks_list_choices":            true,
	"oa_tools_more":                   true,
	// Prepare sends nothing; the send it prepares is checked as a send.
	"oa_messages_prepare": true,
	// Asking the person for full use is the refused turn's way out (S5).
	gateway.ToolMessagesRequestFullTools: true,
}

// replyOnlyAppTools are the app-model binding tools a command call may name
// that only read an open app.
var replyOnlyAppTools = map[string]bool{"app_describe": true, "app_contexts": true, "app_read": true, "app_changes": true, "app_job": true}

// replyOnlyTurn is one inbox's mark. The zero value has no mark.
type replyOnlyTurn struct {
	mu      sync.Mutex
	until   time.Time
	version uint64
	senders []string
	// Earlier reads are local, bounded, and hold no message text. Only
	// paired messages read in the current mark can use the paired route.
	localReads    []replyOnlyRead
	pairedReplies map[string]bool
	// resend holds the receiver chats of undelivered reports the turn read:
	// program and context. The turn may send there to resend or replace the
	// lost message (architect ruling 2026-11-28, 2(b)).
	resend map[string]bool
	// threads holds the sender chats of the local peer messages the turn
	// read: program and context. The turn may send there, in that thread
	// (S5: only sends to anyone other than the thread's sender are refused).
	threads map[string]bool
	now     func() time.Time
}

const replyOnlyReadLimit = 256

type replyOnlyRead struct {
	id, program, context string
}

const replyOnlyEarlierMessage = "This turn can't answer that earlier message. Send a new message to a chat whose message this turn has read, or call oa_messages_request_full_tools to ask the person."
const replyOnlyAsksRefusal = "This chat can't answer questions after a message from another agent. The question stays open for you."

func (b *messagesBackend) codexMessages() bool {
	return nativecli.AgentApplicationBase(b.application) == "oa-codex-integration"
}

func replyOnlyResendKey(program, contextName string) string {
	return program + "\x00" + contextName
}

func (t *replyOnlyTurn) clock() time.Time {
	if t.now != nil {
		return t.now()
	}
	return time.Now()
}

// mark starts or extends the mark with the turn's senders (application
// names) and the IDs of the messages it read, which it may answer.
func (t *replyOnlyTurn) mark(senders []string, read []wire.Message) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.markLocked(senders, read)
}

// markLocked adds to a mark. The caller holds t.mu.
func (t *replyOnlyTurn) markLocked(senders []string, read []wire.Message) {
	now := t.clock()
	if !now.Before(t.until) {
		t.clearLocked()
	}
	t.version++
	t.until = now.Add(replyOnlyLease)
	for _, s := range senders {
		if s != "" && !slices.Contains(t.senders, s) {
			t.senders = append(t.senders, s)
		}
	}
	for _, m := range read {
		if m.Header.Kind != wire.KindNote && m.Header.Kind != wire.KindQuestion && m.Header.Kind != wire.KindReply {
			continue
		}
		// An undelivered report names the chat the lost message was for: its
		// From and FromContext. Its own ID answers nothing.
		if d := m.Header.Delivery; d != nil {
			if *d == wire.DeliveryUndelivered && m.Header.RemoteOrigin == nil && m.Header.Reference == nil && strings.HasPrefix(m.Header.From, "app:") && m.Header.FromContext != "" {
				if t.resend == nil {
					t.resend = map[string]bool{}
				}
				t.resend[replyOnlyResendKey(m.Header.From, m.Header.FromContext)] = true
			}
			continue
		}
		sender, ok := replyOnlySender(m.Header.From, m.Header.RemoteOrigin != nil)
		if !ok {
			continue
		}
		if !slices.Contains(t.senders, sender) {
			t.senders = append(t.senders, sender)
		}
		if m.Header.RemoteOrigin != nil && m.Header.MessageID != "" {
			if t.pairedReplies == nil {
				t.pairedReplies = map[string]bool{}
			}
			t.pairedReplies[m.Header.MessageID] = true
		}
		if m.Header.RemoteOrigin == nil && m.Header.Reference == nil && m.Header.FromContext != "" {
			t.rememberLocked(m.Header)
			if t.threads == nil {
				t.threads = map[string]bool{}
			}
			t.threads[replyOnlyResendKey(m.Header.From, m.Header.FromContext)] = true
		}
	}
}

// rememberLocked keeps one record per local message ID in read order.
func (t *replyOnlyTurn) rememberLocked(header wire.Header) {
	if header.MessageID == "" {
		return
	}
	index := slices.IndexFunc(t.localReads, func(read replyOnlyRead) bool { return read.id == header.MessageID })
	if index >= 0 {
		copy(t.localReads[index:], t.localReads[index+1:])
		t.localReads = t.localReads[:len(t.localReads)-1]
	} else if len(t.localReads) == replyOnlyReadLimit {
		copy(t.localReads, t.localReads[1:])
		t.localReads = t.localReads[:replyOnlyReadLimit-1]
	}
	t.localReads = append(t.localReads, replyOnlyRead{header.MessageID, header.From, header.FromContext})
}

func (t *replyOnlyTurn) rememberedLocked(id string) (replyOnlyRead, bool) {
	for _, read := range t.localReads {
		if read.id == id {
			return read, true
		}
	}
	return replyOnlyRead{}, false
}

func (t *replyOnlyTurn) clearLocked() {
	t.until, t.senders, t.pairedReplies, t.resend, t.threads = time.Time{}, nil, nil, nil, nil
	t.version++
}

// begin marks a new keyed reservation. The earlier turn's sender chats,
// paired replies and resends do not carry into it.
func (t *replyOnlyTurn) begin(senders []string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.clearLocked()
	t.markLocked(senders, nil)
}

// read remembers local body reads in any turn. A live mark also records
// the senders and routes of the current read.
func (t *replyOnlyTurn) read(messages []wire.Message) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.clock().Before(t.until) {
		t.markLocked(nil, messages)
		return
	}
	for _, message := range messages {
		h := message.Header
		if h.Delivery == nil && h.Reference == nil && h.RemoteOrigin == nil && h.FromContext != "" &&
			(h.Kind == wire.KindNote || h.Kind == wire.KindQuestion || h.Kind == wire.KindReply) {
			if _, ok := replyOnlySender(h.From, false); ok {
				t.rememberLocked(h)
			}
		}
	}
}

func (t *replyOnlyTurn) end() {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.clearLocked()
}

// replyOnlyPrograms are the programs a send names: the prepared form's to and
// the one-call form's receiver, each as app:<name>. Empty when it names none.
func replyOnlyPrograms(in gateway.MessagesSendInput) []string {
	programs := []string{}
	if in.To != "" {
		programs = append(programs, in.To)
	}
	if in.Receiver != "" {
		name := gateway.MessageReceiverName(in.Receiver)
		if !strings.HasPrefix(name, "app:") {
			name = "app:" + name
		}
		programs = append(programs, name)
	}
	return programs
}

// threadChats are the contexts of program's sender chats the turn read. The
// caller holds t.mu.
func (t *replyOnlyTurn) threadChats(program string) []string {
	var chats []string
	for key := range t.threads {
		if p, c, _ := strings.Cut(key, "\x00"); p == program {
			chats = append(chats, c)
		}
	}
	return chats
}

// canSendInThread reports a send to the sender chat of a peer message this
// turn read: the prepared form's to and context, or the one-call form's
// receiver and context. The one-call form may leave out the context when the
// turn read from exactly one chat of that program; Prepare then picks it. A
// reply_to must name a local message from the exact destination chat. Withdrawals and paired routes stay
// refused. The backend checks the exact chat again before it sends.
func (t *replyOnlyTurn) canSendInThread(in gateway.MessagesSendInput) bool {
	if t == nil || in.Withdraw != "" || in.WithdrawReference != nil || in.PeerKey != "" || in.ReplyReference != nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.clock().Before(t.until) || len(t.threads) == 0 {
		return false
	}
	var reply replyOnlyRead
	if in.ReplyTo != "" || in.Kind == "reply" {
		var ok bool
		reply, ok = t.rememberedLocked(in.ReplyTo)
		if !ok || !t.threads[replyOnlyResendKey(reply.program, reply.context)] {
			return false
		}
	}
	programs := replyOnlyPrograms(in)
	if len(programs) == 0 {
		return false
	}
	for _, program := range programs {
		if reply.id != "" && (reply.program != program || in.Context != "" && reply.context != in.Context) {
			return false
		}
		if in.Context != "" {
			if !t.threads[replyOnlyResendKey(program, in.Context)] {
				return false
			}
		} else if in.To != "" || len(t.threadChats(program)) != 1 {
			return false
		}
	}
	return true
}

// threadContext is the one sender chat of program the turn read, for a
// Prepare that names no chat; "" when there is none or more than one.
func (t *replyOnlyTurn) threadContext(program string) string {
	if t == nil {
		return ""
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.clock().Before(t.until) {
		return ""
	}
	if chats := t.threadChats(program); len(chats) == 1 {
		return chats[0]
	}
	return ""
}

// canResend reports a send to the exact chat of an undelivered report this
// turn read: the prepared form's to and context, or the one-call form's
// receiver and context. It holds only in a turn no peer message started or
// joined: a turn with senders stays within S5, so a peer cannot steer it to
// the chat of an older unacknowledged report (security review 2026-11-28).
// Replies, withdrawals and paired routes stay refused.
func (t *replyOnlyTurn) canResend(in gateway.MessagesSendInput) bool {
	if t == nil || in.Context == "" || in.ReplyTo != "" || in.ReplyReference != nil || in.Withdraw != "" || in.WithdrawReference != nil || in.PeerKey != "" || in.Kind == "reply" {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.clock().Before(t.until) || len(t.resend) == 0 || len(t.senders) != 0 {
		return false
	}
	programs := replyOnlyPrograms(in)
	if len(programs) == 0 {
		return false
	}
	for _, program := range programs {
		if !t.resend[replyOnlyResendKey(program, in.Context)] {
			return false
		}
	}
	return true
}

func (t *replyOnlyTurn) active() bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.clock().Before(t.until)
}

// state is the live mark's senders; ok is false without one.
func (t *replyOnlyTurn) state() ([]string, bool) {
	senders, _, live := t.versionedState()
	return senders, live
}

func (t *replyOnlyTurn) versionedState() ([]string, uint64, bool) {
	if t == nil {
		return nil, 0, false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.clock().Before(t.until) {
		return nil, t.version, false
	}
	return slices.Clone(t.senders), t.version, true
}

func (t *replyOnlyTurn) current(version uint64) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.version == version && t.clock().Before(t.until)
}

func (t *replyOnlyTurn) canReply(id string) bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if id == "" || !t.clock().Before(t.until) {
		return false
	}
	if t.pairedReplies[id] {
		return true
	}
	read, ok := t.rememberedLocked(id)
	return ok && t.threads[replyOnlyResendKey(read.program, read.context)]
}

func (t *replyOnlyTurn) knowsReply(id string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	_, known := t.rememberedLocked(id)
	return known || t.pairedReplies[id]
}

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
	if len(senders) == 0 {
		return false
	}
	call, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	for _, sender := range senders {
		// A paired computer's sender has no local rule: never full use.
		if strings.HasPrefix(sender, replyOnlyRemote) {
			return false
		}
		if b.decideFullTools != nil {
			if decision, err := b.decideFullTools(call, "app:"+sender); err == nil && decision.Outcome == rightswire.DecisionOutcomePermitted {
				continue
			}
		}
		if !b.conversationFullTools(call, sender) {
			return false
		}
	}
	return true
}

// nativeFullTools is the runtime's Messages.RequestFullTools.
type nativeFullTools interface {
	RequestFullTools(string, string, wire.FullToolsRequest) (wire.FullToolsResult, error)
}

// senderChats are the chats of one local sender the turn read.
func (t *replyOnlyTurn) senderChats(sender string) []string {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.clock().Before(t.until) {
		return nil
	}
	return t.threadChats("app:" + sender)
}

// conversationFullTools reports the person's Allow for every chat of sender
// the turn read; a sender with no chat read has none.
func (b *messagesBackend) conversationFullTools(ctx context.Context, sender string) bool {
	chats := b.replyOnly.senderChats(sender)
	if len(chats) == 0 || b.native == nil {
		return false
	}
	c, err := b.native(ctx)
	if err != nil {
		return false
	}
	native, ok := c.(nativeFullTools)
	if !ok {
		return false
	}
	for _, chat := range chats {
		out, err := native.RequestFullTools(b.inboxInstance(), b.contextName, wire.FullToolsRequest{Sender: "app:" + sender, SenderContext: chat})
		if err != nil || out.Outcome != wire.FullToolsOutcomeAllowed {
			return false
		}
	}
	return true
}

// MessagesRequestFullTools asks the person, through OA's person-only popup,
// to let this reply-only turn's senders use all of this agent's tools in
// each thread the turn read (S5 promotion). It reports the answer that
// stands; a repeat call checks it again.
func (b *messagesBackend) MessagesRequestFullTools(ctx context.Context) (gateway.MessagesFullToolsOutput, error) {
	t := b.turnBackend()
	senders, version, ok := t.replyOnly.versionedState()
	if !ok {
		return gateway.MessagesFullToolsOutput{Outcome: "not_reply_only"}, nil
	}
	unavailable := gateway.MessagesFullToolsOutput{Outcome: "unavailable"}
	if len(senders) == 0 {
		return unavailable, nil
	}
	if t.fullTools(ctx, senders) {
		if t.replyOnly.current(version) {
			return gateway.MessagesFullToolsOutput{Outcome: "allowed"}, nil
		}
		return unavailable, nil
	}
	if t.native == nil || !t.replyOnly.current(version) {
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
		if strings.HasPrefix(sender, replyOnlyRemote) {
			// A paired computer's sender is never promoted (S5 review).
			return gateway.MessagesFullToolsOutput{Outcome: "unavailable"}, nil
		}
		if t.decideFullTools != nil {
			if decision, err := t.decideFullTools(ctx, "app:"+sender); err == nil && decision.Outcome == rightswire.DecisionOutcomePermitted {
				continue
			}
		}
		chats := t.replyOnly.senderChats(sender)
		if len(chats) == 0 {
			return gateway.MessagesFullToolsOutput{Outcome: "not_allowed"}, nil
		}
		slices.Sort(chats)
		for _, chat := range chats {
			if !t.replyOnly.current(version) {
				return unavailable, nil
			}
			out, err := native.RequestFullTools(t.inboxInstance(), t.contextName, wire.FullToolsRequest{Sender: "app:" + sender, SenderContext: chat, Ask: true})
			switch {
			case err != nil:
				return gateway.MessagesFullToolsOutput{Outcome: "unavailable"}, nil
			case out.Outcome == wire.FullToolsOutcomeAllowed:
				continue
			case out.Outcome == wire.FullToolsOutcomePending:
				return gateway.MessagesFullToolsOutput{Outcome: "pending", Question: out.Question}, nil
			case out.Outcome == wire.FullToolsOutcomeNotAllowed:
				return gateway.MessagesFullToolsOutput{Outcome: "not_allowed"}, nil
			default:
				return gateway.MessagesFullToolsOutput{Outcome: "unavailable"}, nil
			}
		}
	}
	if t.fullTools(ctx, senders) && t.replyOnly.current(version) {
		return gateway.MessagesFullToolsOutput{Outcome: "allowed"}, nil
	}
	return unavailable, nil
}

// peerFullTools is the watch result's live answer for a marked turn; nil
// when no mark is live.
func (b *messagesBackend) peerFullTools(ctx context.Context, includeSender bool) (*bool, string) {
	senders, version, ok := b.replyOnly.versionedState()
	if !ok {
		return nil, ""
	}
	title := ""
	if includeSender {
		title = b.senderTitle(ctx, senders)
	}
	full := b.fullTools(ctx, senders)
	if !b.replyOnly.current(version) {
		if !b.replyOnly.active() {
			return nil, ""
		}
		full = false
		title = ""
	}
	return &full, title
}

// PeerFullTools reports the live mark only for Codex body reads. Adapter
// watches use peerFullTools directly.
func (b *messagesBackend) PeerFullTools(ctx context.Context) *bool {
	// A successful body read already checked admission. Keep reporting a
	// live mark when the authority lookup itself has since become unavailable.
	t := b.turnBackend()
	if !t.codexMessages() {
		return nil
	}
	full, _ := t.peerFullTools(ctx, false)
	return full
}

// senderTitle names the turn's first sender in the refusal, as the ruling
// words it ("started by a message from <sender>"): the wake prompt's title
// when OA can vouch for it, else the agent's name from OA's own registration
// of the sender (Claude, Codex, OpenCode, or the registered application
// name). A paired computer's sender is named as one. Peer text never names it.
func (b *messagesBackend) senderTitle(ctx context.Context, senders []string) string {
	if len(senders) == 0 {
		return ""
	}
	if strings.HasPrefix(senders[0], replyOnlyRemote) {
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
	return gateway.MessageAgentTitle(senders[0])
}

// ReplyOnlyRefusal is the gateway's check before any tool call: the
// refusal text for a call a reply-only turn may not make, or "".
func (b *messagesBackend) ReplyOnlyRefusal(ctx context.Context, name string, arguments json.RawMessage) string {
	t := b.turnBackend()
	senders, version, ok := t.replyOnly.versionedState()
	if !ok || replyOnlyAllowed[name] {
		return ""
	}
	if slices.Contains(gateway.AsksAnsweringToolNames(), name) {
		return replyOnlyAsksRefusal
	}
	var replyID string
	switch name {
	case "oa_messages_reply":
		var in gateway.MessagesReplyInput
		if json.Unmarshal(arguments, &in) == nil {
			if t.replyOnly.canReply(in.MessageID) {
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
			if t.replyOnly.canResend(in) || t.replyOnly.canSendInThread(in) {
				return ""
			}
			replyID = in.ReplyTo
		}
	}
	if t.fullTools(ctx, senders) && t.replyOnly.current(version) {
		return ""
	}
	if replyID != "" && !t.replyOnly.knowsReply(replyID) {
		return replyOnlyEarlierMessage
	}
	return replyOnlyReason(t.senderTitle(ctx, senders), t.codexMessages())
}

// replyOnlySendRefusal is the backend's check of the exact chat a send goes
// to, once Prepare chose it: in a reply-only turn it must be a sender chat
// the turn read, or an undelivered report's chat, unless the person allowed
// full use. It returns the refusal reason or "".
func (b *messagesBackend) replyOnlySendRefusal(ctx context.Context, in gateway.MessagesSendInput) string {
	t := b.turnBackend()
	senders, version, ok := t.replyOnly.versionedState()
	if !ok || t.replyOnly.canResend(in) || t.replyOnly.canSendInThread(in) ||
		t.fullTools(ctx, senders) && t.replyOnly.current(version) {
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
	if replyOnlyAppTools[in.Tool] {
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

// replyOnlyRemote prefixes a sender on a paired computer in a mark. No
// local pair rule names it, so its turn never gets full tool use.
const replyOnlyRemote = "remote:"

// replyOnlySender is a mark's name for a message's sender: the local agent's
// application name, or replyOnlyRemote and the sender as the message names it
// for a paired computer's.
func replyOnlySender(from string, remote bool) (string, bool) {
	if remote {
		return replyOnlyRemote + from, from != ""
	}
	name, ok := strings.CutPrefix(from, "app:")
	return name, ok && name != ""
}

// eligibleWakeSenders are the application names whose messages make this
// inbox's wake, as wakeSender reads them.
func (b *messagesBackend) eligibleWakeSenders(headers []wire.Header) []string {
	var names []string
	now := time.Now().UnixMilli()
	for _, h := range headers {
		// A delivery report is OA's notice about this chat's own message;
		// it names no sender of the turn.
		if h.Delivery != nil || h.To != "app:"+b.application || h.Context != b.contextName || h.Refused || h.ExpiresUnixMs <= now {
			continue
		}
		eligible := h.Kind == wire.KindReply || h.Kind == wire.KindNote || h.Kind == wire.KindQuestion && h.TaskState != nil && *h.TaskState == wire.TaskStateSubmitted && h.AnswerByUnixMs > now
		if name, ok := replyOnlySender(h.From, h.RemoteOrigin != nil); eligible && ok && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	return names
}

// incomingMessages are a page's messages addressed to this inbox's own
// program: the peers' notes, questions and replies a turn reads.
func (b *messagesBackend) incomingMessages(messages []wire.Message) []wire.Message {
	var in []wire.Message
	for _, m := range messages {
		if m.Header.To == "app:"+b.application {
			in = append(in, m)
		}
	}
	return in
}
