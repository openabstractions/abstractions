package main

import (
	"encoding/json"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"sort"
	"strconv"
	"strings"
	"time"

	applications "github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

func messageEmptyInboxes(outcome msg.Outcome) msg.InboxPage {
	return msg.InboxPage{Outcome: outcome, Inboxes: []msg.Inbox{}}
}

func (r *messagesReceiver) inboxesList(cursor string) msg.InboxPage {
	page, _ := r.inboxesListNamed(cursor)
	return page
}

// inboxesListNamed also returns what each listed name stands for, keyed by
// program and context, from the same snapshot as the page.
func (r *messagesReceiver) inboxesListNamed(cursor string) (msg.InboxPage, map[string]messageListedName) {
	return r.inboxesListScoped(cursor, true)
}

// inboxesListScoped lists with or without discovered conversations; without
// them it lists open and retained conversations only and waits for nothing.
func (r *messagesReceiver) inboxesListScoped(cursor string, discover bool) (msg.InboxPage, map[string]messageListedName) {
	return r.inboxesListRead(cursor, "", discover, false)
}

// inboxesListWhole is one read of every listed conversation as one page
// without a cursor. Prepare matches its receiver over the whole listing, so
// it never pages and no change between two pages can leave it incomplete.
func (r *messagesReceiver) inboxesListWhole(discover bool) (msg.InboxPage, map[string]messageListedName) {
	return r.inboxesListRead("", "", discover, true)
}

// inboxesListOf is the local listing narrowed to one application: the same
// snapshot the caller gets without it, keeping only that program's rows.
func (r *messagesReceiver) inboxesListOf(cursor, receiver string) msg.InboxPage {
	page, _ := r.inboxesListRead(cursor, receiver, true, false)
	return page
}

// messageRowsOf keeps the rows and permission names of one program; an empty
// program keeps all of them.
func messageRowsOf(program string, rows []msg.Inbox, needs []msg.AgentApplication) ([]msg.Inbox, []msg.AgentApplication) {
	if program == "" {
		return rows, needs
	}
	keptRows := []msg.Inbox{}
	for _, row := range rows {
		if row.Program == program {
			keptRows = append(keptRows, row)
		}
	}
	var keptNeeds []msg.AgentApplication
	for _, need := range needs {
		if need.Program == program {
			keptNeeds = append(keptNeeds, need)
		}
	}
	return keptRows, keptNeeds
}

func (r *messagesReceiver) inboxesListRead(cursor, receiver string, discover, whole bool) (msg.InboxPage, map[string]messageListedName) {
	if len(cursor) > 256 {
		return messageEmptyInboxes(msg.OutcomeInvalid), nil
	}
	if r.host == nil || r.host.messageRights == nil {
		return messageEmptyInboxes(msg.OutcomeUnavailable), nil
	}
	observer, outcome := r.messageObserver("")
	if observer == nil {
		return messageEmptyInboxes(outcome), nil
	}
	defer observer.pin.Close()
	observer.noDiscovery = !discover
	rows, needs, _, digest, err := observer.inboxNamedSnapshot()
	if err != nil {
		return messageEmptyInboxes(msg.OutcomeUnavailable), nil
	}
	rows, needs = messageRowsOf(receiver, rows, needs)
	if receiver != "" {
		digest = messageDigest(digest + "\x00" + receiver)
	}
	page := messageInboxesPage(rows, digest, cursor, needs...)
	if page.Outcome != msg.OutcomePage {
		return page, nil
	}
	current, currentNeeds, names, currentDigest, err := observer.inboxNamedSnapshot()
	if err != nil {
		return messageEmptyInboxes(msg.OutcomeUnavailable), nil
	}
	current, currentNeeds = messageRowsOf(receiver, current, currentNeeds)
	if receiver != "" {
		currentDigest = messageDigest(currentDigest + "\x00" + receiver)
	}
	if cursor != "" && digest != currentDigest {
		return messageEmptyInboxes(msg.OutcomeGap), nil
	}
	// A first page and a whole listing hold no earlier position that a
	// change could invalidate. Their second read rechecks disclosure: the
	// same conversations and the same names to ask permission for. A changed
	// status, title, revision, watch or reach is current content of those
	// same rows, and the page answers it from the second read. With several
	// live chats, requiring mutable fields to match between reads made listing
	// return gap and Send return discovery_incomplete (owner, 2026-11-10).
	if cursor == "" && !messageInboxMembershipEqual(rows, needs, current, currentNeeds) {
		return messageEmptyInboxes(msg.OutcomeGap), nil
	}
	if whole {
		return msg.InboxPage{Outcome: msg.OutcomePage, Inboxes: current, NeedsPermission: currentNeeds}, names
	}
	return messageInboxesPage(current, currentDigest, cursor, currentNeeds...), names
}

// agentApplicationsRead walks the roster without discovery and returns the
// enrolled agent applications this caller may message now or may ask the
// person to message. It opens no conversation and waits for no agent program.
func (r *messagesReceiver) agentApplicationsRead() msg.AgentApplications {
	unavailable := msg.AgentApplications{Outcome: msg.OutcomeUnavailable, AgentApplications: []msg.AgentApplication{}}
	if r.host == nil || r.host.messageRights == nil {
		return unavailable
	}
	observer, outcome := r.messageObserver("")
	if observer == nil {
		return msg.AgentApplications{Outcome: outcome, AgentApplications: []msg.AgentApplication{}}
	}
	defer observer.pin.Close()
	observer.noDiscovery = true
	if _, _, _, _, err := observer.inboxNamedSnapshot(); err != nil {
		return unavailable
	}
	agents := observer.agents
	if agents == nil {
		agents = []msg.AgentApplication{}
	}
	return msg.AgentApplications{Outcome: msg.OutcomePage, AgentApplications: agents}
}

// messageInboxMembershipEqual reports whether two reads disclose the same
// conversations, in the same order, with the same own rows, and the same
// agents to ask permission for.
func messageInboxMembershipEqual(before []msg.Inbox, beforeNeeds []msg.AgentApplication, after []msg.Inbox, afterNeeds []msg.AgentApplication) bool {
	if len(before) != len(after) || len(beforeNeeds) != len(afterNeeds) {
		return false
	}
	for i := range before {
		mine := before[i].Mine != nil && *before[i].Mine
		if before[i].Program != after[i].Program || before[i].Context != after[i].Context || mine != (after[i].Mine != nil && *after[i].Mine) {
			return false
		}
	}
	for i := range beforeNeeds {
		if beforeNeeds[i] != afterNeeds[i] {
			return false
		}
	}
	return true
}

// LastSeenUnixMs is observation telemetry. Snapshot identity and final disclosure
// recheck every other field; the returned rows keep their fresh observation time.
func messageInboxSnapshotRows(rows []msg.Inbox) []msg.Inbox {
	stable := append([]msg.Inbox{}, rows...)
	for i := range stable {
		stable[i].LastSeenUnixMs = 0
	}
	return stable
}

func messageInboxDisclosureEqual(before, after []msg.Inbox) bool {
	x, ex := json.Marshal(messageInboxSnapshotRows(before))
	y, ey := json.Marshal(messageInboxSnapshotRows(after))
	return ex == nil && ey == nil && string(x) == string(y)
}

func messageInboxesPage(rows []msg.Inbox, digest, cursor string, needs ...msg.AgentApplication) msg.InboxPage {
	offset := 0
	if cursor != "" {
		parts := strings.Split(cursor, ".")
		if len(parts) != 3 || parts[0]+"."+parts[1] != digest {
			return messageEmptyInboxes(msg.OutcomeGap)
		}
		var err error
		offset, err = strconv.Atoi(parts[2])
		if err != nil || offset < 0 || offset > len(rows) || strconv.Itoa(offset) != parts[2] {
			return messageEmptyInboxes(msg.OutcomeGap)
		}
	}
	end := offset + 64
	if end > len(rows) {
		end = len(rows)
	}
	page := msg.InboxPage{Outcome: msg.OutcomePage, Inboxes: append([]msg.Inbox{}, rows[offset:end]...)}
	if cursor == "" {
		page.NeedsPermission = append([]msg.AgentApplication(nil), needs...)
	}
	if end < len(rows) {
		page.Cursor = digest + "." + strconv.Itoa(end)
	}
	return page
}

func (o *messageObserver) inboxDiscoverySnapshot() ([]msg.Inbox, []msg.AgentApplication, string, error) {
	rows, needs, _, digest, err := o.inboxNamedSnapshot()
	return rows, needs, digest, err
}

func (o *messageObserver) inboxNamedSnapshot() ([]msg.Inbox, []msg.AgentApplication, map[string]messageListedName, string, error) {
	// Keep the existing row reader's compact error returns while capturing the
	// names-only discovery and listed-name facts in the same authority and
	// snapshot boundary.
	var needs []msg.AgentApplication
	names := map[string]messageListedName{}
	o.agents = nil
	rows, digest, err := o.inboxSnapshotWithDiscovery(&needs, names)
	return rows, needs, names, digest, err
}

type messageInboxRosterFact struct {
	Name, Program string
	State         uint32
	Decision      uint32
}

func (o *messageObserver) inboxSnapshotWithDiscovery(needs *[]msg.AgentApplication, names map[string]messageListedName) ([]msg.Inbox, string, error) {
	if err := o.check(); err != nil {
		return nil, "", err
	}
	r, d := o.r, o.r.host.directory
	if r.host.messageRights == nil || r.host.messageRights.policy == nil {
		return nil, "", errors.New("messages: list permission unavailable")
	}
	// A shared policy outage still refuses the caller's whole view. A target's
	// unavailable eligibility below supplies no disclosure for that target.
	if err := r.host.messageRights.policy.CheckState(r.ctx); err != nil {
		return nil, "", err
	}
	if !d.lockRead(r.ctx) {
		return nil, "", r.ctx.Err()
	}
	if d.nativeInboxesClosed {
		d.mu.RUnlock()
		return nil, "", errors.New("messages: inbox owner closed")
	}
	var rows []nativeInbox
	if b := d.nativeInboxes; b != nil {
		if b.closed {
			d.mu.RUnlock()
			return nil, "", errors.New("messages: inbox owner closed")
		}
		var err error
		rows, err = b.snapshotLocked("")
		if err != nil {
			d.mu.RUnlock()
			return nil, "", err
		}
		rows = d.receivingNativeSnapshotsLocked(rows)
	}
	d.mu.RUnlock()
	defer closeNativeInboxSnapshots(rows)
	visible := []msg.Inbox{}
	// The caller's own conversations: its own native rows and its context.
	ownContexts := map[string]bool{}
	isOwn := func(contextName string) bool {
		return ownContexts[contextName] || messageOwnContext(o.actor, contextName)
	}
	starts := map[string]messageInboxStart{}
	var roster []messageInboxRosterFact
	// The caller is a bound conversation when Send's test holds for every
	// context it can send from (messageSendTargetEligibleTo): Send needs an
	// inbox the caller owns, so every owned inbox must be a chat-* name.
	senderBound := messageCanonicalChatContext(o.actor.returnContext())
	ownedRows := map[string]bool{}
	if _, ownSubject, ownSession, ownProcess, ownErr := inspectNativeInboxPeer(o.pin, d.now()); ownErr == nil {
		unbound := 0
		for _, row := range rows {
			if ownSubject == row.subject && ownSession == row.session && sameInboxProcess(ownProcess, row.process) {
				ownedRows[row.context] = true
				if o.titleApplication != "" {
					ownContexts[row.context] = true
				}
				if !messageCanonicalChatContext(row.context) {
					unbound++
				}
			}
		}
		senderBound = senderBound || len(ownedRows) > 0 && unbound == 0
	}
	// A same-app row is listed only in the sender's project (coordinator E2),
	// as Send admits it (messageSameAppInProject).
	var sameAppProjects map[string]string
	sameAppSender := ""
	inSenderProject := func(contextName string) bool {
		if sameAppProjects == nil {
			sameAppProjects = map[string]string{}
			for _, s := range o.discovered(o.actor.Application) {
				if s.Project != "" {
					sameAppProjects[s.Context] = s.Project
				}
			}
			if kept, err := r.host.messages.retainedChats(r.ctx, o.actor.Account, o.actor.Program); err == nil {
				for _, chat := range kept {
					if chat.Launch != nil && chat.Launch.Cwd != "" {
						if project := messageProject(chat.Launch.Cwd); project != "" {
							sameAppProjects[chat.Context] = project
						}
					}
				}
			}
			sameAppSender = messageSameAppSenderProject(o.actor, sameAppProjects, ownedRows)
		}
		return sameAppSender != "" && sameAppProjects[contextName] == sameAppSender
	}
	// Message permission covers an application. Decide it once for all
	// its live chats in this snapshot. Each row still proves its own
	// process and enrollment. The disclosure pass starts with a fresh map.
	type livePermission struct {
		allowed, reused bool
	}
	permissions := make(map[string]livePermission)
	for _, row := range rows {
		if o.titleApplication != "" && row.application != o.titleApplication {
			continue
		}
		// The exact retained native owner can inspect its own receiving row.
		// Other sessions of the same executable keep the existing disclosure gate.
		_, ownSubject, ownSession, ownProcess, ownErr := inspectNativeInboxPeer(o.pin, d.now())
		if ownErr != nil {
			return nil, "", ownErr
		}
		own := ownSubject == row.subject && ownSession == row.session && sameInboxProcess(ownProcess, row.process)
		if own {
			ownContexts[row.context] = true
		}
		if !own {
			permission, known := permissions[row.application]
			if !known {
				decision := r.host.messageRights.decide(r.ctx, o.subject, ActionApplicationMessage, "app:"+row.application)
				if decision.Outcome == rights.DecisionOutcomeUnavailable {
					return nil, "", errors.New("messages: list permission unavailable")
				}
				permission.allowed = decision.Outcome == rights.DecisionOutcomePermitted
			}
			// A receipt reads one target directly and keeps its per-row checks.
			if o.titleApplication == "" {
				permission.reused = known
				permissions[row.application] = permission
			}
			if !permission.allowed {
				continue
			}
		}
		peer, subject, session, process, err := nativeInboxRowPeer(row.pin, row.held, d.now())
		if err != nil {
			return nil, "", err
		}
		if subject.Account != row.subject.Account || session != row.session || !sameInboxProcess(process, row.process) {
			return nil, "", errors.New("messages: list native owner changed")
		}
		info, allowed, err := d.captureChatHolder(r.ctx, peer, row.application)
		if err != nil {
			return nil, "", err
		}
		if !allowed {
			continue
		}
		if row.admission != nil && !sameNativeInboxAdmission(*row.admission, info) {
			continue
		}
		// Another conversation of the sender's own app is a receiver (owner,
		// 2026-11-09); other inboxes of the same executable stay hidden.
		if !own && (info.Image.Key == o.admission.Image.Key || oasetup.SamePrograms(info.Image.Program, o.actor.Program)) && (!messageSameAppReceivers || !senderBound || !messageCanonicalChatContext(row.context) || isOwn(row.context) || row.application != o.actor.Application || !inSenderProject(row.context)) {
			continue
		}
		// A known chat sees a message at its next turn: messages@1 answers
		// watching and open reach for it.
		inbox := msg.Inbox{Program: "app:" + row.application, Context: row.context, ChatTitle: row.title, Status: nativeMessageHeader(row.status), Revision: row.revision, Watching: true, LastSeenUnixMs: row.seen.UnixMilli(), Reach: new(msg.InboxReachOpen)}
		if own {
			inbox.Mine = new(true)
		}
		starts[messageInboxStartKey(inbox.Program, inbox.Context)] = messageNativeInboxStart(r.host.messages, row)
		visible = append(visible, inbox)
	}
	// A registration write withdraws the published roles until it ends. The
	// listing waits for them to be read again: a partial listing would lose
	// every agent's known chats for that moment.
	if roles := d.roles.Load(); (roles == nil || roles.messaging == nil) && d.v3 != nil {
		if err := d.refreshRoles(r.ctx); err != nil {
			return nil, "", err
		}
		if err := d.refreshMessageParties(r.ctx); err != nil {
			return nil, "", err
		}
	}
	// An approved registered recipe supplies an inactive routing context.
	// This projection performs no start or permission request.
	if roles := d.roles.Load(); roles != nil && roles.messaging != nil {
		if err := roles.messaging.current(r.ctx); err != nil {
			return nil, "", err
		}
		// Every agent's discovery refresh starts before any is waited for.
		// Discovery runs only for agents this sender may message: their
		// decisions come first, and only those agents' refreshes start.
		if o.discoverable == nil && !o.noDiscovery && o.titleApplication == "" {
			o.discoverable = map[string]bool{}
			// The sender's own app tells its own folder for the project scope;
			// its listing is the sender's own conversations.
			if o.actor.Application != "" {
				o.discoverable[o.actor.Application] = true
			}
			for _, agent := range roles.messaging.agents {
				if r.host.messageRights.decide(r.ctx, o.subject, ActionApplicationMessage, "app:"+agent.name).Outcome == rights.DecisionOutcomePermitted {
					o.discoverable[agent.name] = true
				}
			}
		}
		if d.messageAttachWarm != nil && !o.warmed && !o.noDiscovery && o.titleApplication == "" {
			o.warmed = true
			names := make([]string, 0, len(o.discoverable))
			for _, agent := range roles.messaging.agents {
				if o.discoverable[agent.name] {
					names = append(names, agent.name)
				}
			}
			d.messageAttachWarm(r.ctx, names)
		}
		var scope *string
		for _, agent := range roles.messaging.agents {
			if o.titleApplication != "" && agent.name != o.titleApplication {
				continue
			}
			var receiver applicationAgentImage
			target := d.currentAgentEnrollmentImage(r.ctx, agent.name, &receiver)
			fact := messageInboxRosterFact{Name: agent.name, Program: agent.program}
			if target.Enrollment != nil {
				fact.State = uint32(target.Enrollment.State)
			}
			if target.Outcome != applications.OutcomePage || target.Enrollment == nil {
				roster = append(roster, fact)
				continue
			}
			sameAppListed := messageSameAppReceivers && senderBound && target.Enrollment.State == applications.AgentEnrollmentStateEnrolled && receiver.Program != ""
			if !messageSendTargetEligible(o.actor, o.admission, *target.Enrollment, receiver) && !sameAppListed {
				roster = append(roster, fact)
				continue
			}
			sameApp := !messageSendTargetEligible(o.actor, o.admission, *target.Enrollment, receiver)
			decision := r.host.messageRights.decide(r.ctx, o.subject, ActionApplicationMessage, "app:"+agent.name)
			fact.Decision = uint32(decision.Outcome)
			roster = append(roster, fact)
			if decision.Outcome == rights.DecisionOutcomeUnavailable {
				continue
			}
			// The same-app direction is offered too: the person grants it
			// through the same request-access question (ruling 2026-11-09).
			if decision.Outcome == rights.DecisionOutcomeNotGranted || decision.Outcome == rights.DecisionOutcomePermitted {
				descriptor, _, err := d.agentSnapshot(r.ctx, agent.name)
				if err != nil {
					return nil, "", err
				}
				app := msg.AgentApplication{Program: "app:" + agent.name, Title: nativeMessageHeader(d.displayTitleOf(descriptor))}
				if o.titleApplication == "" && len(o.agents) < 64 {
					o.agents = append(o.agents, app)
				}
				if decision.Outcome == rights.DecisionOutcomeNotGranted {
					*needs = append(*needs, app)
				}
			}
			if decision.Outcome != rights.DecisionOutcomePermitted {
				continue
			}
			retained, err := r.host.messages.retainedChats(r.ctx, o.actor.Account, agent.program)
			if err != nil {
				return nil, "", err
			}
			profile, profileErr := d.prepareMessageStart(r.ctx, agent.name)
			for _, chat := range retained {
				if isOwn(chat.Context) || sameApp && !inSenderProject(chat.Context) {
					continue
				}
				found := false
				for _, row := range visible {
					found = found || row.Program == "app:"+agent.name && row.Context == chat.Context
				}
				if !found {
					starts[messageInboxStartKey("app:"+agent.name, chat.Context)] = messageInboxStart{at: time.UnixMilli(chat.LastSeenUnixMs), word: messageLastSeenWord, first: r.host.messages.retainedChatStarted(r.ctx, chat)}
					inbox := retainedChatInbox(agent.name, chat)
					if !chat.Archived {
						inbox.WakeBlocked = r.host.messages.chatWakeBlocked(r.ctx, chat.Account, chat.Program, chat.Context)
						if inbox.WakeBlocked == nil {
							inbox.WakeBlocked = r.host.workNotAllowed(r.ctx, o.actor, messageActor{Account: chat.Account, Program: chat.Program, Application: agent.name, Context: chat.Context})
						}
						if inbox.WakeBlocked != nil {
							inbox.Watching = false
						}
					}
					visible = append(visible, inbox)
				}
			}
			// Discovered conversations of the sender's project (architect
			// ruling 1): one row per chat-* name, never the sender's own.
			if scope == nil {
				project := r.host.messageSenderProjectIn(o.actor, o.discovered, ownContexts)
				scope = &project
			}
			for _, s := range o.discovered(agent.name) {
				if !messageCanonicalChatContext(s.Context) || isOwn(s.Context) || *scope != "" && s.Project != *scope || sameApp && !inSenderProject(s.Context) {
					continue
				}
				listed := false
				for _, row := range visible {
					listed = listed || row.Program == "app:"+agent.name && row.Context == s.Context
				}
				if !listed {
					inbox := discoveredChatInbox(agent.name, s)
					starts[messageInboxStartKey(inbox.Program, inbox.Context)] = messageInboxStart{at: time.UnixMilli(inbox.LastSeenUnixMs), word: messageLastActiveWord}
					visible = append(visible, inbox)
				}
			}
			// A same-app sender reaches only existing chats; Send refuses
			// the recipe's start context to it.
			if sameApp || profileErr != nil || !applicationContextName.MatchString(profile.Context) || d.messageStartChatsOnly {
				// Where starts are limited to existing chats, the recipe's own
				// context is no receiver: a question there would only wait.
				continue
			}
			found := false
			for _, row := range visible {
				found = found || row.Program == "app:"+agent.name && row.Context == profile.Context
			}
			if !found {
				starts[messageInboxStartKey("app:"+agent.name, profile.Context)] = messageInboxStart{}
				visible = append(visible, msg.Inbox{Program: "app:" + agent.name, Context: profile.Context, Status: "Inactive registered receiver", Revision: profile.RegistrationBinding, Reach: new(msg.InboxReachStartsOnQuestion)})
			}
		}
		if err := roles.messaging.current(r.ctx); err != nil {
			return nil, "", err
		}
	}
	sort.Slice(*needs, func(i, j int) bool { return (*needs)[i].Program < (*needs)[j].Program })
	if len(*needs) > 64 {
		*needs = (*needs)[:64]
	}
	sort.Slice(visible, func(i, j int) bool {
		if visible[i].Program != visible[j].Program {
			return visible[i].Program < visible[j].Program
		}
		return visible[i].Context < visible[j].Context
	})
	visible, facts := messageListedInboxNames(visible, starts, d.now())
	if o.titleApplication != "" {
		// A receipt reads one target-app snapshot without minting a public
		// page or cursor. Recheck current sender admission and target rights
		// after collecting and normalizing the candidate titles.
		if err := o.check(); err != nil {
			return nil, "", err
		}
		if o.titleApplication != o.actor.Application && r.host.messageRights.decide(r.ctx, o.subject, ActionApplicationMessage, "app:"+o.titleApplication).Outcome != rights.DecisionOutcomePermitted {
			return nil, "", errors.New("messages: receipt title permission unavailable")
		}
		return visible, "", nil
	}
	raw, err := json.Marshal(struct {
		Epoch, Account, Program, Image string
		Rows                           []msg.Inbox
		NeedsPermission                []msg.AgentApplication
		Roster                         []messageInboxRosterFact
	}{d.epoch, o.actor.Account, o.actor.Program, o.admission.Image.Key, messageInboxSnapshotRows(visible), *needs, roster})
	if err != nil {
		return nil, "", err
	}
	if err := o.check(); err != nil {
		return nil, "", err
	}
	if err := r.host.messageRights.policy.CheckState(r.ctx); err != nil {
		return nil, "", err
	}
	// A shared grant may have been withdrawn while collecting later chats.
	for app, permission := range permissions {
		if !permission.reused || !permission.allowed {
			continue
		}
		if r.host.messageRights.decide(r.ctx, o.subject, ActionApplicationMessage, "app:"+app).Outcome != rights.DecisionOutcomePermitted {
			return nil, "", errors.New("messages: shared inbox permission changed")
		}
	}
	for i, row := range visible {
		names[messageInboxStartKey(row.Program, row.Context)] = facts[i]
		// Activity is display data read after the snapshot identity.
		if row.Reach != nil && *row.Reach == msg.InboxReachOpen {
			visible[i].Activity = d.chatActivities.of(row.Program, row.Context)
		}
	}
	return visible, d.epoch + "." + messageDigest(string(raw)), nil
}
