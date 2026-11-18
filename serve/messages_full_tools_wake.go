package main

import (
	"context"
	"log"

	asks "github.com/openabstractions/abstraction-asks/go"
	askswire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	"github.com/openabstractions/abstraction-facade/go/grants"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// askWakeFullTools raises or joins the full-tools question for a message
// that waits for a closed chat only because its sender may not give the
// receiving program work: the receiving integration declares that a woken
// turn keeps its program's own tools, and the person has no full-tools rule
// for the sender. The question is the one a chat raises in its own turn,
// for the sender's chat. The person's Allow runs the receiver's waiting
// messages again at once; Not now, an expired question and a paired
// computer's sender start nothing.
func (h *applicationsHost) askWakeFullTools(ctx context.Context, r *messageRecord, receiver string, target applicationMessageStartRequest) {
	panel := target.Integration.panel
	if panel == nil || panel.Wake == nil || target.Integration.holdsReplyOnly() {
		return
	}
	request, err := decodeRetainedMessageRequest(r.Spec)
	if err != nil {
		return
	}
	h.askFullToolsFor(ctx, r, messageStateReceiver(r, request), target.Descriptor.Program)
}

// askFullToolsFor raises or joins the full-tools question for r's local
// sender on receiverProgram, for receiving's chat. The person's Allow lets
// the chat's full-level messages, the sender's among them now, wake it once
// more and runs its waiting messages again at once.
func (h *applicationsHost) askFullToolsFor(ctx context.Context, r *messageRecord, receiving messageActor, receiverProgram string) {
	senderChat := r.Actor.fullToolsChat()
	if r.Actor.Remote != nil || senderChat == "" || h.directory == nil {
		return
	}
	receiver := receiving.Application
	sender := r.Actor.Application
	questions := h.messageNotices
	if questions == nil || questions.rights == nil || questions.book == nil || !providerName.MatchString(sender) || !applicationContextName.MatchString(senderChat) {
		return
	}
	subject := rwire.Subject{Account: h.directory.owner, Program: receiverProgram}
	chatRule := grants.MessageFullToolsChatResource(sender, senderChat)
	// The sender chat's title is read in the chat's own turn; here the
	// question names the sending app.
	chat := asks.ChatDisplay{Sender: messageAgentTitle(sender)}
	prepared, err := questions.joinExactFirstUse(ctx, subject, func() asks.Publisher { return asks.Publisher{} }, grants.ApplicationMessageFullToolsAction, chatRule, chat)
	if err != nil || prepared.Outcome != askswire.PermissionOutcomePending || prepared.Joined == nil {
		return
	}
	id := prepared.Joined.ID
	if _, watched := h.wakeFullToolsWatches.LoadOrStore(id, struct{}{}); watched || h.ctx == nil {
		return
	}
	log.Printf("messages: %s chat %s waits for %s: asked the person whether %s may give it work (question %s)", sender, senderChat, receiver, sender, id)
	go func() {
		defer h.wakeFullToolsWatches.Delete(id)
		decided, stop := questions.book.ObserveQuestionWait(id)
		defer stop()
		select {
		case <-h.ctx.Done():
			return
		case <-decided:
		}
		record, found, err := questions.book.ApplicationRecord(id)
		if err != nil || !found || record.Pending() || !record.Yes {
			return
		}
		if h.messages != nil {
			if err := h.messages.uncoverChatWake(h.ctx, receiving.Account, receiving.Program, receiving.Context, true); err != nil {
				log.Printf("messages: %s chat %s: the Allow's wake was not recorded: %v", receiver, receiving.Context, err)
			}
			h.messages.advance()
			h.messages.progress.receiverChanged(receiver)
		}
	}()
}
