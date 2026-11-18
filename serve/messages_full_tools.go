package main

import (
	"log"
	"slices"
	"strings"
	"sync"

	asks "github.com/openabstractions/abstraction-asks/go"
	askswire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstraction-facade/go/grants"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstraction-rights/go/service/enforce"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/nativecli"
)

// Full tools is the receiving app's own permission
// application.message_full_tools on one sender chat,
// app:<sender>/chat/<sender chat>, or on app:<sender> for every chat of that
// sender. The receiving program asks for it through the ordinary first-use
// question, in its own name. The person's Allow is a Rights rule that lasts
// until the person turns it off or either app is removed.

// fullToolsWaits are the chats waiting on each open full-tools question. A
// chat that asked is told the person's answer, and so goes on with its task.
type fullToolsWaits struct {
	mu    sync.Mutex
	chats map[string][]fullToolsWaiter
}

type fullToolsWaiter struct {
	actor  messageActor
	header msg.Header
}

// RequestFullTools is Messages.RequestFullTools, kept for integrations built
// before 0.9.1. The actual retained native owner of a chat reads its
// program's rule for a sender chat whose message reached this chat; with
// ask it raises or joins the ordinary first-use question for that rule, with
// the calling program as the requester.
func (r *messagesReceiver) RequestFullTools(instance, sourceContext string, request msg.FullToolsRequest) (msg.FullToolsResult, error) {
	refuse := func(out msg.FullToolsOutcome, why string) (msg.FullToolsResult, error) {
		log.Printf("messages: full tools refused for %s chat %s from %s chat %s: %s: %s",
			instance, sourceContext, request.Sender, request.SenderContext, out.String(), why)
		return msg.FullToolsResult{Outcome: out}, nil
	}
	if r.remote != nil || r.selectedPeer != "" || r.call == nil {
		return refuse(msg.FullToolsOutcomeForbidden, "remote caller")
	}
	sender, ok := strings.CutPrefix(request.Sender, "app:")
	if !ok || !providerName.MatchString(sender) || !applicationContextName.MatchString(request.SenderContext) || !applicationContextName.MatchString(sourceContext) {
		return refuse(msg.FullToolsOutcomeInvalid, "sender or source context invalid")
	}
	actor, _, _, ok := r.owner(instance, sourceContext)
	if !ok {
		return refuse(msg.FullToolsOutcomeForbidden, "caller does not own the receiving chat")
	}
	store, questions := r.host.messages, r.host.messageNotices
	if store == nil || questions == nil || questions.rights == nil {
		return refuse(msg.FullToolsOutcomeUnavailable, "messages store or questions unavailable")
	}
	// After a lost removals record, no rule is known and no question is
	// admitted until a sweep has run; the request asks for one.
	if !questions.rights.fullToolsReady(r.ctx) {
		return refuse(msg.FullToolsOutcomeUnavailable, "the full-tools rules are being checked after a lost record")
	}
	// The requester is the program bound to this call, never a name the
	// request carries.
	peer, err := r.call.Peer()
	if err != nil {
		return refuse(msg.FullToolsOutcomeForbidden, "caller unbound")
	}
	subject, err := enforce.SubjectFromPeer(peer)
	if err != nil || subject.Account != actor.Account {
		return refuse(msg.FullToolsOutcomeForbidden, "caller unbound")
	}
	// The question is admitted only for a sender chat whose message reached
	// this chat.
	peers, err := store.threads(r.ctx, actor.Account, messageChat{Program: "app:" + actor.Application, Context: sourceContext})
	if err != nil {
		return refuse(msg.FullToolsOutcomeUnavailable, "chat threads unreadable")
	}
	if !slices.ContainsFunc(peers, func(p messageThreadPeer) bool {
		return p.Program == request.Sender && p.Context == request.SenderContext
	}) {
		return refuse(msg.FullToolsOutcomeForbidden, "the two chats share no thread")
	}
	chatRule := grants.MessageFullToolsChatResource(sender, request.SenderContext)
	for _, resource := range []string{chatRule, request.Sender} {
		switch questions.rights.decide(r.ctx, subject, grants.ApplicationMessageFullToolsAction, resource).Outcome {
		case rwire.DecisionOutcomePermitted:
			return msg.FullToolsResult{Outcome: msg.FullToolsOutcomeAllowed}, nil
		case rwire.DecisionOutcomeDenied:
			return refuse(msg.FullToolsOutcomeNotAllowed, "blocked")
		}
	}
	if !request.Ask {
		return refuse(msg.FullToolsOutcomeNotAllowed, "no rule")
	}
	// The question names the sender chat by its title, which the sending app
	// reported: cleaned, and shown only in quotes.
	chat := asks.ChatDisplay{Sender: messageAgentTitle(sender), Title: asks.CleanChatTitle(strings.Map(func(r rune) rune {
		if hiddenDisplayRune(r) {
			return -1
		}
		return r
	}, r.messageChatTitle(request.Sender, request.SenderContext)))}
	prepared, err := questions.joinExactFirstUse(r.ctx, subject, requesterPublisher(peer), grants.ApplicationMessageFullToolsAction, chatRule, chat)
	switch {
	case err != nil:
		return refuse(msg.FullToolsOutcomeUnavailable, err.Error())
	case prepared.Outcome == askswire.PermissionOutcomePermitted:
		return msg.FullToolsResult{Outcome: msg.FullToolsOutcomeAllowed}, nil
	case prepared.Outcome == askswire.PermissionOutcomePending && prepared.Joined != nil:
		h := msg.Header{From: request.Sender, FromContext: request.SenderContext, To: "app:" + actor.Application, Context: sourceContext}
		r.host.awaitFullTools(questions, prepared.Joined.ID, fullToolsWaiter{actor: actor, header: h})
		return msg.FullToolsResult{Outcome: msg.FullToolsOutcomePending, Question: prepared.Joined.ID}, nil
	}
	return refuse(msg.FullToolsOutcomeNotAllowed, "first-use question "+prepared.Outcome.String())
}

// awaitFullTools records that waiter's chat waits on question id. The first
// waiter starts the watch that tells every waiting chat the answer.
func (h *applicationsHost) awaitFullTools(questions *runtimeAsks, id string, waiter fullToolsWaiter) {
	w := &h.fullToolsWaits
	w.mu.Lock()
	if w.chats == nil {
		w.chats = map[string][]fullToolsWaiter{}
	}
	waiting, watched := w.chats[id]
	if !slices.ContainsFunc(waiting, func(o fullToolsWaiter) bool {
		return o.actor.Context == waiter.actor.Context && o.actor.Application == waiter.actor.Application
	}) {
		w.chats[id] = append(waiting, waiter)
	}
	w.mu.Unlock()
	if watched || h.ctx == nil {
		return
	}
	go h.tellFullToolsAnswer(questions, id)
}

// tellFullToolsAnswer waits for the person's answer to question id and
// sends it to every chat waiting on it.
func (h *applicationsHost) tellFullToolsAnswer(questions *runtimeAsks, id string) {
	decided, stop := questions.book.ObserveQuestionWait(id)
	defer stop()
	defer func() {
		h.fullToolsWaits.mu.Lock()
		delete(h.fullToolsWaits.chats, id)
		h.fullToolsWaits.mu.Unlock()
	}()
	select {
	case <-h.ctx.Done():
		return
	case <-decided:
	}
	record, found, err := questions.book.ApplicationRecord(id)
	if err != nil || !found || record.Pending() {
		return
	}
	prefix := messageFullToolsNotNowNotice
	if record.Yes {
		prefix = messageFullToolsAllowedNotice
	}
	h.fullToolsWaits.mu.Lock()
	waiting := h.fullToolsWaits.chats[id]
	h.fullToolsWaits.mu.Unlock()
	for _, waiter := range waiting {
		if err := h.messages.publishPermissionAnswerNotice(h.ctx, waiter.actor, id, "full-tools-answer", "full-tools-notice", prefix, waiter.header); err != nil && h.report != nil {
			h.report(err)
		}
	}
}

// messageAgentTitle names an agent application as the person knows it.
func messageAgentTitle(application string) string {
	if title, ok := integrations.TitleOf(nativecli.AgentApplicationBase(application)); ok {
		return title
	}
	return application
}
