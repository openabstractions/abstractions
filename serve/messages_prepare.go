package main

import (
	"context"
	"errors"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	appservice "github.com/openabstractions/abstraction-facade/go/service/applications"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// messagePrepareDefaultTTLMs is a note's and question's lifetime when Prepare
// names none: 24 hours, which covers a receiver busy in a long turn (architect
// ruling 2026-11-28, 1; MSG-NOTE-EXPIRES-UNREAD).
const messagePrepareDefaultTTLMs = int64(24 * time.Hour / time.Millisecond)

func (r *messagesReceiver) Prepare(instance, sourceContext string, in msg.PrepareRequest) (result msg.PrepareResult, err error) {
	defer func() { r.recordMessageDiscovery("prepare", result.Outcome, result.Reason) }()
	refuse := func(out msg.Outcome, reason string) (msg.PrepareResult, error) {
		return msg.PrepareResult{Outcome: out, Reason: reason}, nil
	}
	if r.remote != nil || r.selectedPeer != "" {
		return refuse(msg.OutcomeForbidden, "remote_sender")
	}
	actor, subject, senderInfo, ok := r.owner(instance, sourceContext)
	if !ok {
		return refuse(msg.OutcomeForbidden, "sender_not_connected")
	}
	if r.host.messages == nil || r.host.messageRights == nil {
		return refuse(msg.OutcomeUnavailable, "")
	}
	if !strings.HasPrefix(in.Receiver, "app:") || !messageReceiverWord(strings.TrimPrefix(in.Receiver, "app:")) || in.Context != "" && !applicationContextName.MatchString(in.Context) {
		return refuse(msg.OutcomeInvalid, "receiver")
	}
	normalizedTitle, titleValid := appservice.NormalizeChatTitle(in.ContextTitle)
	if !titleValid || normalizedTitle != in.ContextTitle {
		return refuse(msg.OutcomeInvalid, "context_title")
	}
	kind := msg.KindQuestion
	if in.Kind != nil {
		kind = *in.Kind
	}
	if kind != msg.KindQuestion && kind != msg.KindNote {
		return refuse(msg.OutcomeInvalid, "kind")
	}
	if !nativeMessageText(in.Subject, in.Body, "prepare") || in.Body == "" {
		return refuse(msg.OutcomeInvalid, "text")
	}
	ttl := in.TTLMs
	if ttl == 0 {
		ttl = messagePrepareDefaultTTLMs
		// A question that names only its answer time lives at least that
		// long; the default lifetime never refuses it.
		if in.AnswerWithinMs > ttl && in.AnswerWithinMs <= 604800000 {
			ttl = in.AnswerWithinMs
		}
	}
	if ttl < 1000 || ttl > 604800000 || in.AnswerWithinMs < 0 || in.AnswerWithinMs > 0 && in.AnswerWithinMs < 1000 || in.AnswerWithinMs > ttl || kind == msg.KindNote && in.AnswerWithinMs != 0 {
		return refuse(msg.OutcomeInvalid, "lifetime")
	}
	name, err := r.host.directory.resolveMessageApplication(r.ctx, strings.TrimPrefix(in.Receiver, "app:"))
	if err != nil {
		if errors.Is(err, errMessageApplicationUnknown) {
			return refuse(msg.OutcomeUnavailable, "not_found")
		}
		if errors.Is(err, errMessageApplicationAmbiguous) {
			return refuse(msg.OutcomeConflict, "ambiguous_receiver")
		}
		return refuse(msg.OutcomeUnavailable, "receiver_unavailable")
	}
	if !providerName.MatchString(name) {
		return refuse(msg.OutcomeInvalid, "receiver")
	}
	in.Receiver = "app:" + name
	var receiver applicationAgentImage
	target := r.host.directory.currentAgentEnrollmentImage(r.ctx, strings.TrimPrefix(in.Receiver, "app:"), &receiver)
	if target.Outcome != applications.OutcomePage {
		return refuse(msg.OutcomeUnavailable, "receiver_unavailable")
	}
	if target.Enrollment == nil {
		return refuse(msg.OutcomeUnavailable, "receiver_unavailable")
	}
	if !messageSendTargetEligibleTo(actor, senderInfo, *target.Enrollment, receiver, in.Context) {
		return refuse(msg.OutcomeForbidden, messageIneligibleReason(*target.Enrollment, receiver))
	}
	r.host.messageRights.prepareAgentMessageClass(r.ctx)
	decision := r.host.messageRights.decide(r.ctx, subject, ActionApplicationMessage, in.Receiver)
	if decision.Outcome == rights.DecisionOutcomeNotGranted || decision.Outcome == rights.DecisionOutcomeDenied {
		marker := "access:" + name
		if len(marker) > 64 {
			return refuse(msg.OutcomeUnavailable, "bound:access_target")
		}
		return refuse(msg.OutcomeForbidden, marker)
	}
	if decision.Outcome != rights.DecisionOutcomePermitted {
		return refuse(msg.OutcomeUnavailable, "receiver_unavailable")
	}
	// A named conversation that is open or retained, such as the chat that
	// just messaged this sender, resolves without discovery; discovery runs
	// only for a conversation those rows do not hold.
	// Prepare matches over one whole read of the listing, so it never pages.
	// The sender's own rows, from the same listing, name the chats whose
	// exchanges the last_exchanged hint reads.
	var mine []messageChat
	listWith := func(discover bool) ([]msg.Inbox, bool, msg.Outcome, string) {
		return messagePrepareCandidates(r.ctx, in, func(msg.InboxQuery) (msg.InboxPage, map[string]messageListedName, error) {
			page, names := r.inboxesListWhole(discover)
			mine = messageMineChats(page)
			return page, names, nil
		})
	}
	ambiguous := func(choices []msg.Inbox) msg.PrepareResult {
		r.markChoiceHints(actor, mine, choices)
		return msg.PrepareResult{Outcome: msg.OutcomeConflict, Reason: "ambiguous_receiver", Choices: choices}
	}
	candidates, choose, outcome, reason := listWith(in.Context == "")
	if in.Context != "" && outcome == msg.OutcomePage && len(candidates) == 0 {
		candidates, choose, outcome, reason = listWith(true)
	}
	if outcome != msg.OutcomePage {
		return refuse(outcome, reason)
	}
	// A name that can pass to another chat, such as a counted or last-active
	// name seen earlier, offers its chats to choose from.
	if choose && len(candidates) > 0 {
		return ambiguous(messageAmbiguousChoices(candidates)), nil
	}
	// A send names its chat. A program name
	// alone sends nothing, with one chat or several: it lists the program's
	// known, unretired chats in messageChoiceOrder.
	if in.Context == "" && in.ContextTitle == "" {
		known := messageKnownChats(candidates)
		if len(known) == 0 {
			return refuse(msg.OutcomeUnavailable, messageNoReachableChat)
		}
		r.markExchanged(actor, mine, known)
		messageChoiceOrder(known, false)
		choices := messageBoundedChoices(known)
		r.markChoiceHints(actor, mine, choices)
		return msg.PrepareResult{Outcome: msg.OutcomeInvalid, Reason: messageChatRequired, Choices: choices}, nil
	}
	if len(candidates) > 1 {
		return ambiguous(messageAmbiguousChoices(candidates)), nil
	}
	if len(candidates) == 0 {
		// Only a sender whose message right to this receiver is granted learns
		// how its last inbox ended; any other sender reads the generic word.
		reason := "receiver_unavailable"
		if r.host.messageRights.decide(r.ctx, subject, ActionApplicationMessage, in.Receiver).Outcome == rights.DecisionOutcomePermitted {
			reason = r.host.directory.receiverAbsence(r.ctx, strings.TrimPrefix(in.Receiver, "app:"), in.Context)
		}
		return refuse(msg.OutcomeUnavailable, reason)
	}
	selected := candidates[0]
	current, _, _, ok := r.owner(instance, sourceContext)
	if !ok || current.Program != actor.Program || current.Application != actor.Application {
		return refuse(msg.OutcomeForbidden, "sender_not_connected")
	}
	key, err := applicationToken()
	if err != nil {
		return refuse(msg.OutcomeUnavailable, "")
	}
	now := r.host.messages.now()
	request := msg.SendRequest{To: selected.Program, Context: selected.Context, Kind: kind, Subject: in.Subject, Body: in.Body, IdempotencyKey: key, ExpiresUnixMs: now.Add(time.Duration(ttl) * time.Millisecond).UnixMilli()}
	if kind == msg.KindQuestion {
		answer := in.AnswerWithinMs
		if answer == 0 {
			answer = ttl
		}
		request.AnswerByUnixMs = now.Add(time.Duration(answer) * time.Millisecond).UnixMilli()
	}
	if _, err := msg.DecodeSendRequest(msg.EncodeSendRequest(&request)); err != nil {
		return refuse(msg.OutcomeInvalid, "request")
	}
	// The result names the chat it prepared for (architect ruling 2026-11-12, (a)).
	result = msg.PrepareResult{Outcome: msg.OutcomePage, SendRequest: &request, ChatTitle: selected.ChatTitle}
	return result, nil
}

// messageNoReachableChat answers a program-only send when the program has no
// known chat. It names no chat.
const messageNoReachableChat = "no_reachable_chat"

// messageChatRequired answers a send that names a program and no chat.
const messageChatRequired = "chat_required"

// messageKnownChats keeps the program's known, unretired chats, latest
// activity first, using context order to break equal times. An open inbox
// and a chat-* row with reach are known; an archived chat lists without
// reach, and the registered recipe's start context is no chat.
func messageKnownChats(candidates []msg.Inbox) []msg.Inbox {
	var known []msg.Inbox
	for _, c := range candidates {
		if c.Reach != nil && (*c.Reach == msg.InboxReachOpen || messageCanonicalChatContext(c.Context)) {
			known = append(known, c)
		}
	}
	sort.SliceStable(known, func(i, j int) bool {
		if known[i].LastSeenUnixMs != known[j].LastSeenUnixMs {
			return known[i].LastSeenUnixMs > known[j].LastSeenUnixMs
		}
		return known[i].Context < known[j].Context
	})
	return known
}

// messageAmbiguousChoices bounds what a title's ambiguous_receiver discloses:
// at most 8 chats, most recently seen first, titles cut to 60 characters.
func messageAmbiguousChoices(rows []msg.Inbox) []msg.Inbox {
	choices := append([]msg.Inbox(nil), rows...)
	messageChoiceOrder(choices, true)
	return messageBoundedChoices(choices)
}

// messageChoiceOrder sorts chats to choose from: the chats open now first,
// then the chats most recently exchanged with the sender, then, with seen,
// the most recently used. Other rows keep the listing's order, latest
// activity first.
func messageChoiceOrder(rows []msg.Inbox, seen bool) {
	open := func(c msg.Inbox) bool { return c.Reach != nil && *c.Reach == msg.InboxReachOpen }
	sort.SliceStable(rows, func(i, j int) bool {
		if open(rows[i]) != open(rows[j]) {
			return open(rows[i])
		}
		if rows[i].LastExchangedUnixMs != rows[j].LastExchangedUnixMs {
			return rows[i].LastExchangedUnixMs > rows[j].LastExchangedUnixMs
		}
		return seen && rows[i].LastSeenUnixMs > rows[j].LastSeenUnixMs
	})
}

// messageBoundedChoices keeps the first 8 rows in their order, with titles
// cut to 60 characters.
func messageBoundedChoices(rows []msg.Inbox) []msg.Inbox {
	choices := append([]msg.Inbox(nil), rows...)
	if len(choices) > 8 {
		choices = choices[:8]
	}
	for i := range choices {
		if title := []rune(choices[i].ChatTitle); len(title) > 60 {
			choices[i].ChatTitle = string(title[:60])
		}
	}
	return choices
}

// Prepare owns this cursor, so a changed read-only snapshot restarts the whole
// collection. Partial candidates never cross attempts. Explicit cursor readers
// retain InboxesList's strict gap contract and all its disclosure rechecks.
// choose reports that the title named a listed name that can move between
// chats; its candidates are then offered as choices, never selected.
// A gap is the event that the listing changed between its two reads, such as
// a chat opening while discovery ran. Collection restarts on each such change
// and ends at one unchanged listing or the caller's deadline, whichever is
// first. A send waits for chats that are still opening.
func messagePrepareCandidates(ctx context.Context, in msg.PrepareRequest, list func(msg.InboxQuery) (msg.InboxPage, map[string]messageListedName, error)) (candidates []msg.Inbox, choose bool, outcome msg.Outcome, reason string) {
	for {
		var rows []msg.Inbox
		names := map[string]messageListedName{}
		cursor := ""
		seen := map[string]bool{}
		for {
			if ctx.Err() != nil {
				return nil, false, msg.OutcomeUnavailable, "discovery_incomplete"
			}
			page, listed, err := list(msg.InboxQuery{Cursor: cursor})
			if ctx.Err() != nil {
				return nil, false, msg.OutcomeUnavailable, "discovery_incomplete"
			}
			if err != nil {
				return nil, false, msg.OutcomeUnavailable, "discovery_incomplete"
			}
			if page.Outcome == msg.OutcomeGap {
				break
			}
			if page.Outcome != msg.OutcomePage {
				return nil, false, page.Outcome, ""
			}
			for key, name := range listed {
				names[key] = name
			}
			for _, inbox := range page.Inboxes {
				if inbox.Program == in.Receiver && (in.Context == "" || inbox.Context == in.Context) {
					rows = append(rows, inbox)
				}
			}
			if page.Cursor == "" {
				candidates, choose = messageListedNameMatches(rows, names, in.ContextTitle)
				// A context names one chat itself; the title then only confirms it.
				return candidates, choose && in.Context == "", msg.OutcomePage, ""
			}
			if seen[page.Cursor] {
				return nil, false, msg.OutcomeUnavailable, "discovery_incomplete"
			}
			seen[page.Cursor] = true
			cursor = page.Cursor
		}
	}
}

// The fixed hint vocabulary of ambiguous_receiver choices (architect ruling
// P3, 2026-11-22). Hints are shown to the sending agent and never acted on.
// last_typed needs the person-typed signal (P16's in-process origin), which
// is not established yet, so no row carries it.
const (
	messageHintLastExchanged = "last_exchanged"
	messageHintLastTyped     = "last_typed"
)

// messageMineChats names the caller's own rows of one listing.
func messageMineChats(page msg.InboxPage) []messageChat {
	var mine []messageChat
	for _, row := range page.Inboxes {
		if row.Mine != nil && *row.Mine {
			mine = append(mine, messageChat{Program: row.Program, Context: row.Context})
		}
	}
	return mine
}

// messageExchanged reads when each chat last sent a message to, or received
// one from, the calling chat or one of the caller's own rows. The times are
// display data; a damaged index shows none.
func (r *messagesReceiver) messageExchanged(account string, senders []messageChat) map[messageChat]int64 {
	at := map[messageChat]int64{}
	if r.host == nil || r.host.messages == nil {
		return at
	}
	read := map[messageChat]bool{}
	for _, sender := range senders {
		if read[sender] {
			continue
		}
		read[sender] = true
		peers, err := r.host.messages.threads(r.ctx, account, sender)
		if err != nil {
			r.reportMessageError("thread index read", err)
			continue
		}
		for _, peer := range peers {
			chat := messageChat{Program: peer.Program, Context: peer.Context}
			if peer.At > at[chat] {
				at[chat] = peer.At
			}
		}
	}
	return at
}

func messageActorChats(actor messageActor, mine []messageChat) []messageChat {
	return append([]messageChat{{Program: "app:" + actor.Application, Context: actor.returnContext()}}, mine...)
}

// markExchanged sets last_exchanged_unix_ms on each row that exchanged a
// message with the sending chat.
func (r *messagesReceiver) markExchanged(actor messageActor, mine []messageChat, rows []msg.Inbox) {
	at := r.messageExchanged(actor.Account, messageActorChats(actor, mine))
	for i := range rows {
		rows[i].LastExchangedUnixMs = at[messageChat{Program: rows[i].Program, Context: rows[i].Context}]
	}
}

// markChoiceHints marks last_exchanged on the one choice the sending chat
// last sent a message to or received one from. Prepare reaches this only
// after the sender's message right to the program is permitted.
func (r *messagesReceiver) markChoiceHints(actor messageActor, mine []messageChat, choices []msg.Inbox) {
	if len(choices) == 0 {
		return
	}
	at := r.messageExchanged(actor.Account, messageActorChats(actor, mine))
	best, latest := -1, int64(0)
	for i, choice := range choices {
		if t := at[messageChat{Program: choice.Program, Context: choice.Context}]; t > latest {
			best, latest = i, t
		}
	}
	if best >= 0 {
		choices[best].Hints = append(choices[best].Hints, messageHintLastExchanged)
	}
}

// messageReceiverWord reports a receiver word Prepare resolves: 1 to 64
// bytes of valid UTF-8 with no control, line-break or direction character
// and no space at either end. The resolved name is checked as an app name.
func messageReceiverWord(word string) bool {
	if len(word) == 0 || len(word) > 64 || !utf8.ValidString(word) || strings.TrimSpace(word) != word {
		return false
	}
	for _, r := range word {
		if unicode.IsControl(r) || unicode.In(r, unicode.Zl, unicode.Zp) || unicode.Is(unicode.Bidi_Control, r) {
			return false
		}
	}
	return true
}
