package gateway

import (
	"slices"
	"strings"
	"sync"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// A turn OA starts in a chat because another agent's message arrived is a
// reply-only turn until the person allows more. ReplyOnlyTurn is one inbox's
// mark of such a turn; the host's helper starts and ends it from its wake and
// turn signals, and its ReplyOnlyGate refuses the tools the mark withholds.

// ReplyOnlyLease bounds a mark no turn signal ends: the wake ticket lease.
const ReplyOnlyLease = 30 * time.Minute

// ReplyOnlyReason is the refusal the ruling words. limitsHostTools is the
// host's declaration that a woken turn's own tools are limited as well;
// without it OA limits only its own tools and says so.
func ReplyOnlyReason(sender string, limitsHostTools bool) string {
	if sender == "" {
		sender = "another agent"
	}
	if !limitsHostTools {
		return "OpenAbstractions is limiting this chat after a message from " + sender + ". To do more, call oa_messages_request_full_tools to ask the person. If that cannot change this, end your turn and tell the person."
	}
	return "This turn was started by a message from " + sender + ". Ask the person to allow more for tasks from that chat. Call oa_messages_request_full_tools to ask. If that cannot change this, end your turn and tell the person."
}

// replyOnlyKept are OA's tools a reply-only turn keeps: reading and replying
// in the thread and the read-only tools (models, apps, app state, job status,
// OA's own API description). oa_messages_reply and
// oa_applications_command_call have their own checks.
var replyOnlyKept = map[string]bool{
	ToolMessagesWait:                  true,
	ToolMessagesRead:                  true,
	"oa_messages_watch":               true,
	ToolMessagesInboxOpen:             true,
	ToolMessagesInboxesList:           true,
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
	ToolToolsMore:                     true,
	// Prepare sends nothing; the send it prepares is checked as a send.
	ToolMessagesPrepare: true,
	// Asking the person for full use is the refused turn's way out (S5).
	ToolMessagesRequestFullTools: true,
}

// ReplyOnlyKeeps reports one of OA's tools a reply-only turn keeps. A host
// keeps its own adapter's lifecycle tools beside these.
func ReplyOnlyKeeps(tool string) bool { return replyOnlyKept[tool] }

// replyOnlyAppTools are the app-model binding tools a command call may name
// that only read an open app.
var replyOnlyAppTools = map[string]bool{"app_describe": true, "app_contexts": true, "app_read": true, "app_changes": true, "app_job": true}

// ReplyOnlyReadsApp reports an app-model binding tool that only reads an
// open app, which a reply-only turn's command call may name.
func ReplyOnlyReadsApp(tool string) bool { return replyOnlyAppTools[tool] }

// ReplyOnlyTurn is one inbox's mark. The zero value has no mark.
type ReplyOnlyTurn struct {
	mu         sync.Mutex
	until      time.Time
	generation uint64
	senders    []string
	// Earlier reads are local, bounded, and hold no message text. Only
	// paired messages read in the current mark can use the paired route.
	localReads    []replyOnlyRead
	pairedReplies map[string]bool
	// threads holds the sender chats of the local peer messages the turn
	// read: program and context. The turn may send there, in that thread
	// (S5: only sends to anyone other than the thread's sender are refused).
	threads map[string]bool
	// wakeChats holds the sender chats named by the wake message headers
	// before the body read: program and context. They let full-tools checks
	// know the chat from the wake on; sending and replying still need a read.
	wakeChats map[string]bool
	// prompt is the host prompt id whose turn owns this mark. While set, the
	// mark survives turn end and the lease until a person prompt replaces it
	// or the chat ends.
	prompt                           string
	answerID, answerFrom, answerChat string
	// lost records whether any wake prompt went missing. Missing prompts answer
	// limited and make request_full_tools answer read_first; they do not
	// limit a person's own step.
	lost bool
	// free is the last wake prompt id whose reservation began no mark. Its
	// steps are limited only by a mark a later read starts.
	free string
	// person is the prompt id of the adapter's person-turn signal, until the
	// turn ends, a wake is reserved or a pointer is issued: a read then
	// answers that prompt. A signal without a prompt id sets none.
	person string
	// Now is the mark's clock; nil reads time.Now.
	Now func() time.Time
}

const replyOnlyReadLimit = 256

type replyOnlyRead struct {
	id, program, context string
}

func replyOnlyResendKey(program, contextName string) string {
	return program + "\x00" + contextName
}

// liveLocked reports a mark that names at least one sender. A mark with no
// sender has nobody to ask the person about and limits nothing.
func (t *ReplyOnlyTurn) liveLocked() bool {
	return len(t.senders) > 0 && (t.prompt != "" || t.clock().Before(t.until))
}

// replyOnlyAgentText reports senders or a read that carries another agent's
// text: a note, question or reply with a sender and no delivery report.
func replyOnlyAgentText(senders []string, read []wire.Message) bool {
	if slices.ContainsFunc(senders, func(s string) bool { return s != "" }) {
		return true
	}
	for _, m := range read {
		h := m.Header
		if h.Delivery != nil || h.Kind != wire.KindNote && h.Kind != wire.KindQuestion && h.Kind != wire.KindReply {
			continue
		}
		if _, ok := ReplyOnlySender(h.From, h.RemoteOrigin != nil); ok {
			return true
		}
	}
	return false
}

func (t *ReplyOnlyTurn) clock() time.Time {
	if t.Now != nil {
		return t.Now()
	}
	return time.Now()
}

// mark starts or extends the mark with the turn's senders (application
// names) and the IDs of the messages it read, which it may answer. Only
// another agent's text starts a mark. A woken read of OA's delivery reports
// alone extends a live mark; without one it opens the turn's lease with no
// sender, which limits nothing until a read in the same lease brings
// another agent's text.
func (t *ReplyOnlyTurn) Mark(senders []string, read []wire.Message) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.person = ""
	if !t.liveLocked() && !replyOnlyAgentText(senders, read) {
		now := t.clock()
		if t.prompt == "" && !now.Before(t.until) {
			t.clearLocked()
		}
		if len(t.senders) == 0 {
			t.until = now.Add(ReplyOnlyLease)
		}
		return
	}
	t.markLocked(senders, read)
}

// markLocked adds to a mark. The caller holds t.mu.
func (t *ReplyOnlyTurn) markLocked(senders []string, read []wire.Message) {
	now := t.clock()
	if t.prompt == "" && !now.Before(t.until) {
		t.clearLocked()
	}
	if t.prompt == "" && t.free != "" {
		// A mark started in a free wake prompt's turn binds to that prompt.
		t.prompt, t.free = t.free, ""
	}
	t.generation++
	t.until = now.Add(ReplyOnlyLease)
	for _, s := range senders {
		if s != "" && !slices.Contains(t.senders, s) {
			t.senders = append(t.senders, s)
		}
	}
	for _, m := range read {
		if m.Header.Kind != wire.KindNote && m.Header.Kind != wire.KindQuestion && m.Header.Kind != wire.KindReply {
			continue
		}
		// A delivery report is OA's own text and answers nothing.
		if m.Header.Delivery != nil {
			continue
		}
		sender, ok := ReplyOnlySender(m.Header.From, m.Header.RemoteOrigin != nil)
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
func (t *ReplyOnlyTurn) rememberLocked(header wire.Header) {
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

func (t *ReplyOnlyTurn) rememberedLocked(id string) (replyOnlyRead, bool) {
	for _, read := range t.localReads {
		if read.id == id {
			return read, true
		}
	}
	return replyOnlyRead{}, false
}

func (t *ReplyOnlyTurn) clearLocked() {
	t.answerID, t.answerFrom, t.answerChat = "", "", ""
	t.until, t.senders, t.pairedReplies, t.threads, t.wakeChats, t.prompt, t.lost = time.Time{}, nil, nil, nil, nil, "", false
	t.generation++
}

// NoteLostPrompt records a wake prompt id OA has no live mark for. Its steps
// answer limited; request_full_tools then answers read_first, never
// not_reply_only, while a person's own steps stay free.
func (t *ReplyOnlyTurn) NoteLostPrompt(promptID string) {
	if t == nil || promptID == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.lost = true
}

// FreePrompt records a wake prompt id whose reservation began no mark, so
// its steps are not taken for a lost record.
func (t *ReplyOnlyTurn) FreePrompt(promptID string) {
	if t == nil || promptID == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.person = ""
	if t.prompt != promptID {
		t.free = promptID
	}
}

// IsFreePrompt reports a wake prompt id whose reservation began no mark and
// that no mark has taken since.
func (t *ReplyOnlyTurn) IsFreePrompt(promptID string) bool {
	if t == nil || promptID == "" {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.free == promptID && t.prompt != promptID
}

// Lost reports any wake prompt id OA has no record for.
func (t *ReplyOnlyTurn) Lost() bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.lost
}

// ExpectAnswer binds the pending question to the turn that requested it.
func (t *ReplyOnlyTurn) ExpectAnswer(version uint64, id, from, chat string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.generation == version && t.prompt != "" {
		t.answerID, t.answerFrom, t.answerChat = id, from, chat
	}
}

// ResumeAnswer transfers the mark once. The notice carries no permission.
// Keep all senders, including any added since the question was asked.
func (t *ReplyOnlyTurn) ResumeAnswer(prompt string, h wire.Header) {
	if t == nil || prompt == "" || h.Delivery == nil || *h.Delivery != wire.DeliveryDelivered || h.RemoteOrigin != nil || h.Refused {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.answerID == "" || h.From != t.answerFrom || h.FromContext != t.answerChat {
		return
	}
	if h.MessageID != "oa-tools-allowed-"+t.answerID && h.MessageID != "oa-tools-not-now-"+t.answerID {
		return
	}
	t.prompt = prompt
	t.answerID, t.answerFrom, t.answerChat = "", "", ""
	t.generation++
}

// EndTurn ends the ordinary lease mark at the adapter's turn signal. A mark
// bound to a host prompt id stays, so a retried prompt gets the same answer.
func (t *ReplyOnlyTurn) EndTurn() {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.person = ""
	if t.prompt != "" {
		return
	}
	t.clearLocked()
}

// PromptState reports the active prompt-bound mark for promptID. A mark for
// another prompt is a person's prompt and is not limited.
func (t *ReplyOnlyTurn) PromptState(promptID string) (bool, []string, uint64) {
	if t == nil || promptID == "" {
		return false, nil, 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.prompt == "" || t.prompt != promptID {
		return false, nil, 0
	}
	return true, slices.Clone(t.senders), t.generation
}

// begin marks a new keyed reservation. The earlier turn's sender chats,
// paired replies and resends do not carry into it.
func (t *ReplyOnlyTurn) Begin(senders []string) {
	t.BeginWake(senders, nil)
}

// BeginWake marks a new keyed reservation whose wake headers already name the
// sender chats, before the body read.
func (t *ReplyOnlyTurn) BeginWake(senders []string, headers []wire.Header) {
	t.BeginWakePrompt(senders, headers, "")
}

// MarkWake extends a keyless adapter's mark with the wake headers, which name
// the sender chats before the body read.
func (t *ReplyOnlyTurn) MarkWake(senders []string, headers []wire.Header) {
	t.MarkWakePrompt(senders, headers, "")
}

// BeginWakePrompt marks a new keyed reservation for a host wake prompt id.
// The prompt-bound mark lasts until a person prompt replaces it or the chat
// ends, not by the lease or a turn-ended signal.
func (t *ReplyOnlyTurn) BeginWakePrompt(senders []string, headers []wire.Header, promptID string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.clearLocked()
	t.person = ""
	t.markLocked(senders, nil)
	t.wakeChatsLocked(headers)
	t.prompt = promptID
}

// MarkWakePrompt extends a keyless adapter's mark and binds its wake prompt.
func (t *ReplyOnlyTurn) MarkWakePrompt(senders []string, headers []wire.Header, promptID string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.person = ""
	t.markLocked(senders, nil)
	t.wakeChatsLocked(headers)
	if promptID != "" {
		t.prompt = promptID
	}
}

func (t *ReplyOnlyTurn) wakeChatsLocked(headers []wire.Header) {
	for _, h := range headers {
		if h.Delivery != nil || h.Reference != nil || h.RemoteOrigin != nil || h.FromContext == "" {
			continue
		}
		if h.Kind != wire.KindNote && h.Kind != wire.KindQuestion && h.Kind != wire.KindReply {
			continue
		}
		if _, ok := ReplyOnlySender(h.From, false); !ok {
			continue
		}
		if t.wakeChats == nil {
			t.wakeChats = map[string]bool{}
		}
		t.wakeChats[replyOnlyResendKey(h.From, h.FromContext)] = true
	}
}

// read remembers local body reads in any turn. A live mark also records
// the senders and routes of the current read, and another agent's text read
// within a woken turn's lease, or within a free wake prompt's turn, starts
// the mark.
func (t *ReplyOnlyTurn) Read(messages []wire.Message) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	woken := t.clock().Before(t.until) || t.free != "" && t.prompt == ""
	if t.liveLocked() || woken && replyOnlyAgentText(nil, messages) {
		t.markLocked(nil, messages)
		return
	}
	for _, message := range messages {
		h := message.Header
		if h.Delivery == nil && h.Reference == nil && h.RemoteOrigin == nil && h.FromContext != "" &&
			(h.Kind == wire.KindNote || h.Kind == wire.KindQuestion || h.Kind == wire.KindReply) {
			if _, ok := ReplyOnlySender(h.From, false); ok {
				t.rememberLocked(h)
			}
		}
	}
}

// End ends every mark at the adapter's person-turn signal and opens the
// turn of the person's prompt promptID.
func (t *ReplyOnlyTurn) End(promptID string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.clearLocked()
	t.free = ""
	t.person = promptID
}

// PointerIssued closes the person's turn when OA issues a wake pointer: the
// next read may be the pointer's turn.
func (t *ReplyOnlyTurn) PointerIssued() {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.person = ""
}

// PersonTurn reports a turn the person started, proven by the adapter's
// person-turn signal for one prompt, that no turn end, wake reservation or
// pointer has closed since.
func (t *ReplyOnlyTurn) PersonTurn() bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.person != ""
}

// replyOnlyPrograms are the programs a send names: the prepared form's to and
// the one-call form's receiver, each as app:<name>. Empty when it names none.
func replyOnlyPrograms(names AgentNames, in MessagesSendInput) []string {
	programs := []string{}
	if in.To != "" {
		programs = append(programs, in.To)
	}
	if in.Receiver != "" {
		name := ReceiverName(names, in.Receiver)
		if !strings.HasPrefix(name, "app:") {
			name = "app:" + name
		}
		programs = append(programs, name)
	}
	return programs
}

// threadChats are the contexts of program's sender chats the turn read. The
// caller holds t.mu.
func (t *ReplyOnlyTurn) threadChats(program string) []string {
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
func (t *ReplyOnlyTurn) CanSendInThread(names AgentNames, in MessagesSendInput) bool {
	if t == nil || in.Withdraw != "" || in.WithdrawReference != nil || in.PeerKey != "" || in.ReplyReference != nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.liveLocked() || len(t.threads) == 0 {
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
	programs := replyOnlyPrograms(names, in)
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
func (t *ReplyOnlyTurn) ThreadContext(program string) string {
	if t == nil {
		return ""
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.liveLocked() {
		return ""
	}
	if chats := t.threadChats(program); len(chats) == 1 {
		return chats[0]
	}
	return ""
}

func (t *ReplyOnlyTurn) Active() bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.liveLocked()
}

// state is the live mark's senders; ok is false without one.
func (t *ReplyOnlyTurn) State() ([]string, bool) {
	senders, _, live := t.VersionedState()
	return senders, live
}

func (t *ReplyOnlyTurn) VersionedState() ([]string, uint64, bool) {
	if t == nil {
		return nil, 0, false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.liveLocked() {
		return nil, t.generation, false
	}
	return slices.Clone(t.senders), t.generation, true
}

func (t *ReplyOnlyTurn) Current(version uint64) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.generation == version && t.liveLocked()
}

func (t *ReplyOnlyTurn) CanReply(id string) bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if id == "" || !t.liveLocked() {
		return false
	}
	if t.pairedReplies[id] {
		return true
	}
	read, ok := t.rememberedLocked(id)
	return ok && t.threads[replyOnlyResendKey(read.program, read.context)]
}

func (t *ReplyOnlyTurn) KnowsReply(id string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	_, known := t.rememberedLocked(id)
	return known || t.pairedReplies[id]
}

// SenderChats are the chats of one local sender the turn read or the wake
// headers named, for full-tools checks.
func (t *ReplyOnlyTurn) SenderChats(sender string) []string {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.liveLocked() {
		return nil
	}
	program := "app:" + sender
	chats := t.threadChats(program)
	for key := range t.wakeChats {
		if p, c, _ := strings.Cut(key, "\x00"); p == program && !slices.Contains(chats, c) {
			chats = append(chats, c)
		}
	}
	return chats
}

// ReplyOnlyRemote prefixes a sender on a paired computer in a mark. No
// local pair rule names it, so its turn never gets full tool use.
const ReplyOnlyRemote = "remote:"

// ReplyOnlySender is a mark's name for a message's sender: the local agent's
// application name, or ReplyOnlyRemote and the sender as the message names it
// for a paired computer's. Every paired computer's message is another
// agent's, also one that names no sender.
func ReplyOnlySender(from string, remote bool) (string, bool) {
	if remote {
		return ReplyOnlyRemote + from, true
	}
	name, ok := strings.CutPrefix(from, "app:")
	return name, ok && name != ""
}
