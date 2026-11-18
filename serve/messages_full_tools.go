package main

import (
	"context"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	asks "github.com/openabstractions/abstraction-asks/go"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstraction-identity/listen"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/nativecli"
)

// S5 promotion (decisions/RULING-2026-11-22-S5-reply-only.md, 0.9.0): an
// agent whose turn a peer's message started, and so is reply-only, may ask
// for full use of its tools in that one conversation. The runtime asks the
// person as itself, in a person-only popup it words from its own catalogue:
// "Let <sender>'s messages use all of <receiver>'s tools in this
// conversation?" with "Allow for this conversation" and "Not now". No
// answerer, responder or agent answers it (asks RuntimeOnlyKey, ASK-O17), and
// only an operator Allow from the Panel window or its presenter counts. The
// answer is kept in this runtime's memory per account, receiving program and
// chat, sender and sender chat: the thread. It ends after 24 hours or when
// the runtime stops. A new conversation is a new pair of chats, so the answer
// never reaches another thread. It writes no Rights rule.

const (
	// messageFullToolsLifetime is how long an Allow lasts.
	messageFullToolsLifetime = 24 * time.Hour
	// messageFullToolsAskLifetime is how long the question waits for the
	// person before it is withdrawn.
	messageFullToolsAskLifetime = 15 * time.Minute
	// messageFullToolsAgain paces a new question after Not now or an
	// unanswered one, so a peer-steered agent cannot keep the popup up.
	messageFullToolsAgain = 10 * time.Minute
	// messageFullToolsPending bounds the questions open at once, across all
	// programs; each receiving program holds at most one.
	messageFullToolsPending = 4
	// messageFullToolsHeld bounds the threads the runtime remembers.
	messageFullToolsHeld = 256
)

// messageFullToolsThread is one thread as the answer is kept: the receiving
// account, kept program, application and chat, and the sending agent and its
// chat.
type messageFullToolsThread struct {
	Account, Program, Application, Context, Sender, SenderContext string
}

type messageFullToolsState struct {
	until    time.Time // the Allow's end; zero without one
	question string    // the open question's ID
	expires  time.Time // when the open question is withdrawn
	// opened are the two chats' inboxes when the question was asked: the
	// receiving chat's and, when it was open, the sender chat's. An Allow
	// ends when either closes (ruling 2026-11-28, 3).
	opened [2]time.Time
}

// messageFullToolsChat is one receiving chat, the unit of pacing: after Not
// now or an unanswered question, none of its threads asks again for
// messageFullToolsAgain, so a peer with many chats cannot keep asking.
type messageFullToolsChat struct {
	Account, Program, Application, Context string
}

func (thread messageFullToolsThread) chat() messageFullToolsChat {
	return messageFullToolsChat{thread.Account, thread.Program, thread.Application, thread.Context}
}

// messageFullTools is the runtime's record of the person's answers.
type messageFullTools struct {
	ctx  context.Context
	asks *runtimeAsks
	// self is the runtime's own program, the asker of the question.
	self func() string
	now  func() time.Time

	mu      sync.Mutex
	threads map[messageFullToolsThread]*messageFullToolsState
	again   map[messageFullToolsChat]time.Time
	workers sync.WaitGroup
}

func newMessageFullTools(ctx context.Context, a *runtimeAsks, self func() string) *messageFullTools {
	return &messageFullTools{ctx: ctx, asks: a, self: self, now: time.Now, threads: map[messageFullToolsThread]*messageFullToolsState{}, again: map[messageFullToolsChat]time.Time{}}
}

// messageFullToolsWords are the popup's words: the agents as the person
// knows them and the two chats' titles.
type messageFullToolsWords struct {
	Sender, Receiver, SenderChat, ReceiverChat string
}

// decide answers one thread: allowed with its end, pending, or not allowed.
// With ask and no Allow, open question and pacing, it asks the person.
//
// opened are the two chats' inboxes now (zero for a closed one). An Allow
// holds only while the inboxes it was asked under are still the open ones.
func (f *messageFullTools) decide(thread messageFullToolsThread, ask bool, words messageFullToolsWords, opened [2]time.Time) msg.FullToolsResult {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := f.now()
	state := f.threads[thread]
	if state != nil && now.Before(state.until) {
		if state.opened[0] == opened[0] && (state.opened[1].IsZero() || state.opened[1] == opened[1]) {
			return msg.FullToolsResult{Outcome: msg.FullToolsOutcomeAllowed, UntilUnixMs: state.until.UnixMilli()}
		}
		// A chat's inbox closed since the Allow: it ended.
		state.until = time.Time{}
	}
	if state != nil && state.question != "" {
		return msg.FullToolsResult{Outcome: msg.FullToolsOutcomePending, Question: state.question}
	}
	if !ask || now.Before(f.again[thread.chat()]) {
		return msg.FullToolsResult{Outcome: msg.FullToolsOutcomeNotAllowed}
	}
	// One open question per receiving program: a second request answers with
	// the open one (ruling 2026-11-28, 4).
	for key, open := range f.threads {
		if open.question != "" && key.Account == thread.Account && key.Program == thread.Program {
			return msg.FullToolsResult{Outcome: msg.FullToolsOutcomePending, Question: open.question}
		}
	}
	if f.asks == nil || f.asks.book == nil || !f.roomLocked(thread) {
		return msg.FullToolsResult{Outcome: msg.FullToolsOutcomeUnavailable}
	}
	code := newChangeCode()
	expires := now.Add(messageFullToolsAskLifetime)
	slots := map[string]string{"sender": words.Sender, "receiver": words.Receiver, "senderchat": words.SenderChat, "receiverchat": words.ReceiverChat,
		"code": code, "until": expires.UTC().Format(time.RFC3339)}
	record, outcome, err := f.asks.book.AskApplicationAs(f.asks.scope, f.self(), "messages-full-tools:"+code, asks.MessagesFullToolsKey, slots,
		listen.Seen{Why: "runtime-owned full tool use in one conversation"}, asks.Publisher{})
	if err != nil || outcome != "pending" {
		if err != nil && f.asks.report != nil {
			f.asks.report(err)
		}
		return msg.FullToolsResult{Outcome: msg.FullToolsOutcomeUnavailable}
	}
	if state == nil {
		state = &messageFullToolsState{}
		f.threads[thread] = state
	}
	state.question, state.expires, state.opened = record.ID, expires, opened
	f.workers.Add(1)
	go func() {
		defer f.workers.Done()
		f.settle(thread, record.ID, expires)
	}()
	return msg.FullToolsResult{Outcome: msg.FullToolsOutcomePending, Question: record.ID}
}

// roomLocked bounds the open questions and the remembered threads: a thread
// with no live Allow and no open question leaves first.
func (f *messageFullTools) roomLocked(thread messageFullToolsThread) bool {
	pending := 0
	for _, state := range f.threads {
		if state.question != "" {
			pending++
		}
	}
	if pending >= messageFullToolsPending {
		return false
	}
	if _, held := f.threads[thread]; held || len(f.threads) < messageFullToolsHeld {
		return true
	}
	now := f.now()
	for key, state := range f.threads {
		if state.question == "" && !now.Before(state.until) {
			delete(f.threads, key)
			return true
		}
	}
	return false
}

// settle waits for the person's answer or the question's end, then records
// it: an operator Allow on this exact runtime question, in time, allows the
// thread for messageFullToolsLifetime from the answer.
func (f *messageFullTools) settle(thread messageFullToolsThread, id string, expires time.Time) {
	decided, stop := f.asks.book.ObserveQuestionWait(id)
	defer stop()
	timer := time.NewTimer(expires.Sub(f.now()))
	defer timer.Stop()
	select {
	case <-f.ctx.Done():
		// The next start withdraws the question (RuntimeBound); the answer
		// lived only in this memory.
		return
	case <-decided:
	case <-timer.C:
		//unchecked: the record is read next, whatever the withdrawal did
		_, _, _ = f.asks.book.RetirePendingApplicationAuthorized(id, func() error { return nil })
	}
	until := time.Time{}
	if record, found, err := f.asks.book.ApplicationRecord(id); err == nil && found && !record.Pending() && !record.Answered.After(expires) &&
		record.Key == asks.MessagesFullToolsKey && record.AskerProgram == f.self() && record.AnsweredBy == asks.AnsweredByOperator &&
		record.Option == "allow" && record.Yes {
		until = record.Answered.Add(messageFullToolsLifetime)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	state := f.threads[thread]
	if state == nil || state.question != id {
		return
	}
	state.question = ""
	if until.IsZero() {
		f.again[thread.chat()] = f.now().Add(messageFullToolsAgain)
		for chat, at := range f.again {
			if !f.now().Before(at) {
				delete(f.again, chat)
			}
		}
		return
	}
	state.until = until
}

// RequestFullTools is Messages.RequestFullTools: the actual retained native owner of a
// chat reads, or with ask requests, the person's answer for one thread whose
// sender's message reached this chat.
func (r *messagesReceiver) RequestFullTools(instance, sourceContext string, request msg.FullToolsRequest) (msg.FullToolsResult, error) {
	refuse := func(out msg.FullToolsOutcome) (msg.FullToolsResult, error) {
		return msg.FullToolsResult{Outcome: out}, nil
	}
	if r.remote != nil || r.selectedPeer != "" {
		return refuse(msg.FullToolsOutcomeForbidden)
	}
	sender, ok := strings.CutPrefix(request.Sender, "app:")
	if !ok || !providerName.MatchString(sender) || !applicationContextName.MatchString(request.SenderContext) || !applicationContextName.MatchString(sourceContext) {
		return refuse(msg.FullToolsOutcomeInvalid)
	}
	actor, _, _, ok := r.owner(instance, sourceContext)
	if !ok {
		return refuse(msg.FullToolsOutcomeForbidden)
	}
	store, grants := r.host.messages, r.host.messageFullTools
	if store == nil || grants == nil {
		return refuse(msg.FullToolsOutcomeUnavailable)
	}
	// The two chats share a thread: a message passed between them.
	peers, err := store.threads(r.ctx, actor.Account, messageChat{Program: "app:" + actor.Application, Context: sourceContext})
	if err != nil {
		return refuse(msg.FullToolsOutcomeUnavailable)
	}
	if !slices.ContainsFunc(peers, func(p messageThreadPeer) bool {
		return p.Program == request.Sender && p.Context == request.SenderContext
	}) {
		return refuse(msg.FullToolsOutcomeForbidden)
	}
	thread := messageFullToolsThread{Account: actor.Account, Program: actor.Program, Application: actor.Application, Context: sourceContext, Sender: request.Sender, SenderContext: request.SenderContext}
	words := messageFullToolsWords{Sender: messageAgentTitle(sender), Receiver: messageAgentTitle(actor.Application)}
	if request.Ask {
		words.SenderChat = messageFullToolsChatWords(r.messageChatTitle(request.Sender, request.SenderContext))
		words.ReceiverChat = messageFullToolsChatWords(r.messageChatTitle("app:"+actor.Application, sourceContext))
	}
	opened := [2]time.Time{r.host.directory.nativeInboxOpened(actor.Application, sourceContext), r.host.directory.nativeInboxOpened(sender, request.SenderContext)}
	if opened[0].IsZero() {
		return refuse(msg.FullToolsOutcomeForbidden)
	}
	return grants.decide(thread, request.Ask, words, opened), nil
}

// messageFullToolsChatWords is a chat's title as the popup shows it: one
// plain line cut at 64 characters, or "Untitled chat". It is the
// application's text, shown as such (ruling 2026-11-28, 4).
func messageFullToolsChatWords(title string) string {
	title = strings.Join(strings.FieldsFunc(title, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || unicode.IsSpace(r) }), " ")
	if title == "" {
		return "Untitled chat"
	}
	if runes := []rune(title); len(runes) > 64 {
		title = string(runes[:63]) + "…"
	}
	return title
}

// nativeInboxOpened is when the live inbox of application's chat opened, or
// zero when none is open. A reopened inbox has a later time.
func (d *applicationDirectory) nativeInboxOpened(application, contextName string) time.Time {
	d.mu.Lock()
	defer d.unlock()
	b := d.nativeInboxes
	if b == nil || b.closed {
		return time.Time{}
	}
	row := b.rows[application+"\x00"+contextName]
	if row == nil || !d.nativeInboxLiveLocked(row, d.now()) {
		return time.Time{}
	}
	return row.opened
}

// messageAgentTitle names an agent application as the person knows it.
func messageAgentTitle(application string) string {
	if title, ok := integrations.TitleOf(nativecli.AgentApplicationBase(application)); ok {
		return title
	}
	return application
}
