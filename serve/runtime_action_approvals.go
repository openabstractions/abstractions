package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"log"
	"slices"
	"strings"
	"sync"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	askswire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	asksservice "github.com/openabstractions/abstraction-asks/go/application"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstraction-rights/go/service/enforce"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/nativecli"
)

// approvalAnswerer reports whether an app's chats may answer action
// approvals: only an app whose kept Panel manifest declares that its helper
// states how each chat turn started. A helper routing label reads the
// declaration of its family's registration.
var approvalAnswerer = func(ctx context.Context, d *applicationDirectory, application string) bool {
	if d == nil {
		return false
	}
	for _, name := range []string{application, nativecli.AgentApplicationBase(application)} {
		if name != "" && d.declaresTurnStart(ctx, name) {
			return true
		}
	}
	return false
}

// declaresTurnStart reports whether the enabled app's kept Panel manifest
// declares wake with states_turn_start.
func (d *applicationDirectory) declaresTurnStart(ctx context.Context, name string) bool {
	if !d.lockRead(ctx) {
		return false
	}
	defer d.mu.RUnlock()
	v, _ := d.keptPanelLocked(name)
	return v != nil && v.Wake != nil && v.Wake.StatesTurnStart
}

// declaresStopsTurn reports whether the enabled app's kept Panel manifest
// declares wake with stops_turn.
func (d *applicationDirectory) declaresStopsTurn(ctx context.Context, name string) bool {
	if !d.lockRead(ctx) {
		return false
	}
	defer d.mu.RUnlock()
	v, _ := d.keptPanelLocked(name)
	return v != nil && v.Wake != nil && v.Wake.StopsTurn
}

// Action approvals: an agent app stops one tool call until someone approves
// it. The asking helper raises it for one of its own open chats; an
// answering chat the person allowed for that app may answer it once.

// peerChat is the open inbox of contextName held by peer's own process.
func (d *applicationDirectory) peerChat(ctx context.Context, peer *identity.Peer, contextName string) (nativeInbox, bool) {
	subject, err := rightsSubjectOf(peer)
	proc, proof := peer.Process.Get()
	if err != nil || proof < identity.ProofPID || proc.PID <= 0 || !d.lockRead(ctx) {
		return nativeInbox{}, false
	}
	defer d.mu.RUnlock()
	if d.nativeInboxes == nil || d.nativeInboxes.closed {
		return nativeInbox{}, false
	}
	now := d.now()
	for _, row := range d.nativeInboxes.rows {
		if row.context == contextName && row.subject.Account == subject.Account && sameInboxProcess(row.process, proc) && d.nativeInboxLiveLocked(row, now) {
			return *row, true
		}
	}
	return nativeInbox{}, false
}

// askingChat is the open inbox of contextName held by program.
func (d *applicationDirectory) askingChat(ctx context.Context, account, program, contextName string) (nativeInbox, bool) {
	if !d.lockRead(ctx) {
		return nativeInbox{}, false
	}
	defer d.mu.RUnlock()
	if d.nativeInboxes == nil || d.nativeInboxes.closed {
		return nativeInbox{}, false
	}
	now := d.now()
	for _, row := range d.nativeInboxes.rows {
		if row.context == contextName && row.subject.Account == account && oasetup.SamePrograms(row.subject.Program, program) && d.nativeInboxLiveLocked(row, now) {
			return *row, true
		}
	}
	return nativeInbox{}, false
}

// authorizeActionAsk admits an action approval only for an open chat of the
// asking helper's own process, and decides whether an agent may answer it.
func (a *runtimeAsks) authorizeActionAsk(ctx context.Context, peer *identity.Peer, action askswire.ActionApproval) (bool, error) {
	d := a.rights.applications
	if d == nil {
		return false, asksservice.ErrOperatorForbidden
	}
	asking, ok := d.peerChat(ctx, peer, action.Context)
	if !ok {
		log.Printf("asks: action approval refused: chat %s is no open chat of the asking program", action.Context)
		return false, asksservice.ErrOperatorForbidden
	}
	if err := actionApprovalAnswerable(action, boxProtected(a.boxes)); err != nil {
		log.Printf("asks: action approval %s in chat %s goes to the person: %v", action.Kind, action.Context, err)
		return false, nil
	}
	a.askActionPair(ctx, asking, action.Context)
	return true, nil
}

// skippedActionPairs holds the asking chats whose pair question waited for
// a reconnecting chat, keyed by account, asking app and asking chat. An
// entry whose asking chat has closed leaves at the next entry's store.
var skippedActionPairs sync.Map

// skippedPair is the asking chat of one skippedActionPairs entry.
type skippedPair struct{ account, application, context string }

func skippedPairKey(asking nativeInbox, askingContext string) string {
	return asking.subject.Account + "\x00" + asking.application + "\x00" + askingContext
}

// askActionPair asks the person the pair question once, for the chat that
// would be told of the asking chat's approval if the person allowed it.
// While that place is held by a reconnecting chat the question waits, and
// askSkippedPair asks it once that chat is back.
func (a *runtimeAsks) askActionPair(ctx context.Context, asking nativeInbox, askingContext string) {
	row, facts, ok, waiting := a.wakeCandidateOrWait(ctx, asking, askingContext, true)
	key := skippedPairKey(asking, askingContext)
	if waiting {
		if d := a.rights.applications; d != nil {
			skippedActionPairs.Range(func(k, v any) bool {
				p := v.(skippedPair)
				if _, open := d.openChat(ctx, p.account, p.application, p.context); !open {
					skippedActionPairs.Delete(k)
				}
				return true
			})
		}
		skippedActionPairs.Store(key, skippedPair{asking.subject.Account, asking.application, askingContext})
		return
	}
	skippedActionPairs.Delete(key)
	if !ok || facts.pair != rwire.DecisionOutcomeNotGranted {
		return
	}
	var publisher func() asks.Publisher
	if row.pin != nil {
		publisher = requesterPublisher(row.pin.Captured())
	} else {
		publisher = requesterPublisher(nil)
	}
	a.admitActionPairOnce(ctx, row.subject, publisher, "app:"+asking.application)
}

// askSkippedPair asks the pair question of c's asking chat when it waited
// for a reconnecting chat: a listing chat is open again.
func (a *runtimeAsks) askSkippedPair(ctx context.Context, peer *identity.Peer, c asks.ChoiceCandidate) {
	d := a.rights.applications
	if c.Action == nil || d == nil {
		return
	}
	subject, err := rightsSubjectOf(peer)
	if err != nil {
		return
	}
	asking, ok := d.askingChat(ctx, subject.Account, c.AskerProgram, c.Action.Context)
	if !ok {
		return
	}
	if _, skipped := skippedActionPairs.Load(skippedPairKey(asking, c.Action.Context)); skipped {
		a.askActionPair(ctx, asking, c.Action.Context)
	}
}

// actionRefusalsLogged holds each answering chat and cause already logged.
var actionRefusalsLogged sync.Map

// actionAnswerRefused refuses an answering chat, and logs the refusal once
// per chat and cause: a chat lists approvals on every watch round.
func actionAnswerRefused(c asks.ChoiceCandidate, answering, cause string) error {
	if _, logged := actionRefusalsLogged.LoadOrStore(answering+"\x00"+cause, struct{}{}); !logged {
		log.Printf("asks: action approval %s refused for chat %s: %s", c.Record.ID, answering, cause)
	}
	return asksservice.ErrResponderForbidden
}

// prepareActionAnswerer prepares the rights' answering-rule holder before
// the Book edit: the pair rule is an answering rule, and deciding it reads
// application roles, which read the Book.
func (a *runtimeAsks) prepareActionAnswerer(ctx context.Context) (context.Context, error) {
	if a.rights == nil || a.rights.policy == nil {
		return ctx, nil
	}
	return a.rights.policy.PrepareMetaHolderContext(ctx)
}

// authorizeActionAnswerer decides whether the answering chat may see and
// answer one action approval now: the person allowed the answering program
// to answer the asking app, the two are different apps and chats that share
// a message thread, the asking app cannot direct the answering app with
// full tools, no other agent's message woke the answering turn, and an
// answer comes from a turn whose start the runtime holds. Only a listing
// chooses and tells a chat; wake is true for the one chat told of the
// approval.
func (a *runtimeAsks) authorizeActionAnswerer(ctx context.Context, peer *identity.Peer, answeringContext string, c asks.ChoiceCandidate, listing bool) (bool, error) {
	if listing {
		a.askSkippedPair(ctx, peer, c)
	}
	answering, asking, err := a.checkActionAnswerer(ctx, peer, answeringContext, c, !listing)
	if err != nil || !listing {
		return false, err
	}
	chosen, _, ok := a.wakeCandidate(ctx, asking, c.Action.Context, false)
	if !ok || chosen.application != answering.application || chosen.context != answeringContext {
		return false, nil
	}
	d := a.rights.applications
	if !d.approvalOffers.offered(answering.application, answeringContext, c.Record.ID) {
		wake := approvalWakeRow{Account: answering.subject.Account, Program: answering.subject.Program, Asking: asking.application + "\x00" + c.Action.Context, ID: c.Record.ID}
		if a.rights.approvalWake == nil || !a.rights.approvalWake(ctx, answering.application, asking.subject.Program, wake) {
			return false, nil
		}
		chat := approvalChat{account: answering.subject.Account, application: answering.application, context: answeringContext, asking: asking.application}
		if first := d.approvalOffers.offer(chat, c.Record.ID, d.now()); first {
			a.endApprovalOffersWhenDue(ctx, c.Record.ID)
		}
		a.approvalRecord(ctx, answering, answeringContext, asking.application, c.Record.ID, serviceEventStateWaiting)
	}
	return true, nil
}

// checkActionAnswerer is the check of authorizeActionAnswerer; answer also
// needs the answering turn's start for c.
func (a *runtimeAsks) checkActionAnswerer(ctx context.Context, peer *identity.Peer, answeringContext string, c asks.ChoiceCandidate, answer bool) (nativeInbox, nativeInbox, error) {
	d := a.rights.applications
	if c.Action == nil || d == nil {
		return nativeInbox{}, nativeInbox{}, asksservice.ErrResponderForbidden
	}
	subject, err := rightsSubjectOf(peer)
	if err != nil {
		return nativeInbox{}, nativeInbox{}, asksservice.ErrResponderForbidden
	}
	answering, ok := d.peerChat(ctx, peer, answeringContext)
	if !ok {
		return nativeInbox{}, nativeInbox{}, actionAnswerRefused(c, answeringContext, "no open chat of the answering program")
	}
	asking, ok := d.askingChat(ctx, subject.Account, c.AskerProgram, c.Action.Context)
	if !ok {
		return nativeInbox{}, nativeInbox{}, actionAnswerRefused(c, answeringContext, "the asking chat is gone")
	}
	facts, err := a.answerFacts(ctx, answering, asking, c.Action.Context)
	if err != nil {
		return nativeInbox{}, nativeInbox{}, err
	}
	facts.sameProgram = facts.sameProgram || oasetup.SamePrograms(subject.Program, c.AskerProgram)
	if answer {
		facts.needsStart, facts.start = true, d.turnStart(answering, c.Record.ID)
	}
	switch cause := actionAnswerCause(facts); {
	case cause == "":
		return answering, asking, nil
	case facts.pair == rwire.DecisionOutcomeUnavailable && cause == causeRightsUnavailable:
		return nativeInbox{}, nativeInbox{}, errors.New("asks: rights unavailable")
	default:
		return nativeInbox{}, nativeInbox{}, actionAnswerRefused(c, answeringContext, cause)
	}
}

// answerFacts reads what decides whether the answering chat may answer for
// the asking chat.
func (a *runtimeAsks) answerFacts(ctx context.Context, answering, asking nativeInbox, askingContext string) (actionAnswerFacts, error) {
	d := a.rights.applications
	account := answering.subject.Account
	facts := actionAnswerFacts{
		answeringApp: answering.application, askingApp: asking.application,
		answeringChat: answering.context, askingChat: askingContext,
		sameProgram:  oasetup.SamePrograms(answering.subject.Program, asking.subject.Program),
		cannotAnswer: !approvalAnswerer(ctx, d, answering.application),
	}
	if a.rights.messageThreads != nil {
		threads, err := a.rights.messageThreads(ctx, account, messageChat{Program: "app:" + answering.application, Context: answering.context})
		if err != nil {
			return facts, fmt.Errorf("asks: message threads unavailable: %w", err)
		}
		for _, t := range threads {
			facts.sharedThread = facts.sharedThread || t.Program == "app:"+asking.application && t.Context == askingContext
		}
	}
	receiving := answering.subject.Program
	if answering.admission != nil {
		receiving = answering.admission.Image.Program
	}
	// The person allows full tools for a whole app or for one of its chats;
	// either yes lets the asking chat direct the answering app.
	receiver := rwire.Subject{Account: account, Program: receiving}
	facts.fullTools = a.rights.decide(ctx, receiver, grants.ApplicationMessageFullToolsAction, "app:"+asking.application).Outcome
	if refusedDecision(facts.fullTools) {
		facts.fullTools = a.rights.decide(ctx, receiver, grants.ApplicationMessageFullToolsAction, grants.MessageFullToolsChatResource(asking.application, askingContext)).Outcome
	}
	facts.woken = d.messageWakes.woken(answering.application, answering.context, d.now())
	// The pair rule belongs to the answering helper's held name, the subject
	// its inbox row carries, so updates of the agent or helper keep it.
	facts.pair = a.rights.decide(ctx, answering.subject, asks.AnswerAction, "app:"+asking.application).Outcome
	return facts, nil
}

// actionAnswerFacts are what the runtime read about one answer: both chats,
// their thread, the full-tools rule from the asking app to the answering
// one, whether another agent woke the answering turn, the person's pair
// rule, and for an answer, the start of the answering turn the runtime holds.
type actionAnswerFacts struct {
	answeringApp, askingApp, answeringChat, askingChat string
	sameProgram, sharedThread, woken, cannotAnswer     bool
	needsStart                                         bool
	start                                              turnStarter
	fullTools, pair                                    rwire.DecisionOutcome
}

const (
	causeRightsUnavailable = "rights unavailable"
	causeNotAllowedYet     = "the person has not allowed it yet"
	causeNoTurnStart       = "nobody stated how this turn started"
)

// actionAnswerCause is why an answering chat may not answer, or "" when it
// may.
func actionAnswerCause(f actionAnswerFacts) string {
	switch {
	case f.sameProgram || f.answeringApp == f.askingApp:
		return "an app answers for itself"
	case f.cannotAnswer:
		return "this app cannot answer approvals"
	case f.answeringChat == f.askingChat:
		return "the asking chat answers itself"
	case !f.sharedThread:
		return "the two chats share no message thread"
	case !refusedDecision(f.fullTools):
		return "the asking app may direct the answering app with full tools"
	case f.woken:
		return "another agent's message started this turn"
	case f.needsStart && f.start == turnStarterUnknown:
		return causeNoTurnStart
	case f.pair == rwire.DecisionOutcomePermitted:
		return ""
	case f.pair == rwire.DecisionOutcomeNotGranted:
		return causeNotAllowedYet
	case f.pair == rwire.DecisionOutcomeUnavailable:
		return causeRightsUnavailable
	}
	return "the person refused it"
}

func peerPublisherFunc(peer *identity.Peer) func() asks.Publisher {
	return func() asks.Publisher { return peerPublisher(peer) }
}

// actionPairAdmissions holds the pair questions being admitted, one per
// answering subject and asking app.
var actionPairAdmissions = struct {
	sync.Mutex
	running map[string]bool
}{running: map[string]bool{}}

// admitActionPairOnce admits the pair question after the caller's check
// returns, since an answer runs that check inside the Book edit. A second
// call for the same pair while one runs starts nothing.
func (a *runtimeAsks) admitActionPairOnce(ctx context.Context, subject rwire.Subject, publisher func() asks.Publisher, resource string) {
	key := subject.Account + "\x00" + subject.Program + "\x00" + resource
	actionPairAdmissions.Lock()
	if actionPairAdmissions.running[key] {
		actionPairAdmissions.Unlock()
		return
	}
	actionPairAdmissions.running[key] = true
	actionPairAdmissions.Unlock()
	go func() {
		defer func() {
			actionPairAdmissions.Lock()
			delete(actionPairAdmissions.running, key)
			actionPairAdmissions.Unlock()
		}()
		// The runtime's lifetime bounds the admission, so shutdown stops it.
		life := context.WithoutCancel(ctx)
		if d := a.rights.applications; d != nil && d.pendingLife != nil {
			life = d.pendingLife
		}
		a.admitFirstUse(life, subject, publisher, asks.AnswerAction, resource)
	}()
}

// actionAnsweredLine is the Activity line of one answer from an answering
// chat: the recorded action, both apps, both chats, the option and who
// started the answering turn. The command itself stays out of it.
// turnStarter is who started the answering chat's turn, as the runtime's
// record holds it.
type turnStarter int

const (
	turnStarterUnknown turnStarter = iota
	turnStartedByPerson
	turnStartedByOA
)

// turnStart is the start of answering's current turn the runtime holds for
// the approval id: OpenAbstractions' wake for that approval, the person's
// start its helper reported, or unknown.
func (d *applicationDirectory) turnStart(answering nativeInbox, id string) turnStarter {
	if slices.Contains(d.approvalWakes.origin(answering.application, answering.context, d.now()), id) {
		return turnStartedByOA
	}
	if d.personTurns.held(answering.application, answering.context, answering.instance) {
		return turnStartedByPerson
	}
	return turnStarterUnknown
}

func actionAnsweredLine(answering, asking, answeringChat, askingChat, action, option string, starter turnStarter) string {
	verb := "refused " + asking + ":"
	if option == asks.ActionApprovalOnce {
		verb = "allowed " + asking + " once:"
	}
	line := answering + " " + verb + " " + action
	if askingChat != "" {
		line += " (" + asking + " chat '" + askingChat + "')"
	}
	if answeringChat != "" {
		line += ", from " + answering + " chat '" + answeringChat + "'"
	}
	switch starter {
	case turnStartedByOA:
		return line + ". OpenAbstractions started " + answering + "'s turn."
	case turnStartedByPerson:
		return line + ". You started " + answering + "'s turn."
	}
	return line + "."
}

// actionUnusedLine is the Activity line of an answer the asking app did
// not use.
func actionUnusedLine(answering, asking, action string) string {
	return asking + " did not use " + answering + "'s answer: " + action + ". The answer given in " + asking + " stands."
}

// actionAnswered writes the Activity line of a recorded answer and its log
// line, which names the kind and tool without the command.
func (a *runtimeAsks) actionAnswered(ctx context.Context, peer *identity.Peer, answeringContext string, c asks.ChoiceCandidate, option string) {
	d := a.rights.applications
	if d == nil || c.Action == nil {
		return
	}
	// The answer is recorded: its line is written even when the answering
	// chat has closed since.
	answering, ok := d.peerChat(ctx, peer, answeringContext)
	answeringTitle := "Another app"
	if ok {
		answeringTitle = d.messageApplicationTitle(ctx, answering.application)
	}
	account := answering.subject.Account
	if subject, err := rightsSubjectOf(peer); err == nil {
		account = subject.Account
	}
	asking, _ := d.askingChat(ctx, account, c.AskerProgram, c.Action.Context)
	askingTitle := d.askerDisplayTitle(ctx, c)
	if asking.application != "" {
		askingTitle = d.messageApplicationTitle(ctx, asking.application)
	}
	starter := turnStarterUnknown
	if ok {
		starter = d.turnStart(answering, c.Record.ID)
	}
	a.answeredBy.Store(c.Record.ID, answeringTitle)
	if ok {
		a.approvalRecord(ctx, answering, answeringContext, asking.application, c.Record.ID, serviceEventStateAnswered)
	}
	a.endApprovalOffers(ctx, c.Record.ID, serviceEventStateAnswered, approvalChat{application: answering.application, context: answeringContext})
	log.Printf("asks: action approval %s (%s, tool %s) answered %s by %s chat %s", c.Record.ID, c.Action.Kind, c.Action.Tool, option, answering.application, answeringContext)
	if d.activity != nil {
		d.activity("asks.action.answered", actionAnsweredLine(answeringTitle, askingTitle, answering.chatTitle, asking.chatTitle, asks.ActionApprovalTitle(*c.Action), option, starter),
			map[string]string{"question": c.Record.ID, "kind": c.Action.Kind.String(), "tool": c.Action.Tool, "option": option, "answering": answering.application, "asking": asking.application})
	}
}

// actionAnswererName is the held name of the answering chat's helper: the
// subject its inbox row carries, which the person's pair rule is written
// to. A moved helper answers under its app's registered program.
func (a *runtimeAsks) actionAnswererName(ctx context.Context, peer *identity.Peer, answeringContext string) (string, bool) {
	d := a.rights.applications
	if d == nil {
		return "", false
	}
	answering, ok := d.peerChat(ctx, peer, answeringContext)
	return answering.subject.Program, ok && answering.subject.Program != ""
}

// actionUnused writes the Activity line of an answer the asking app did not
// use: its own dialog took the person's answer, or never took the agent's.
func (a *runtimeAsks) actionUnused(ctx context.Context, peer *identity.Peer, c asks.ChoiceCandidate) {
	d := a.rights.applications
	if d == nil || c.Action == nil {
		return
	}
	answeringTitle := "Another app"
	if title, ok := a.answeredBy.LoadAndDelete(c.Record.ID); ok {
		answeringTitle = title.(string)
	}
	askingTitle := d.askerDisplayTitle(ctx, c)
	if subject, err := rightsSubjectOf(peer); err == nil {
		if asking, ok := d.askingChat(ctx, subject.Account, c.AskerProgram, c.Action.Context); ok {
			askingTitle = d.messageApplicationTitle(ctx, asking.application)
		}
	}
	log.Printf("asks: action approval %s (%s, tool %s): the asking app did not use the answer", c.Record.ID, c.Action.Kind, c.Action.Tool)
	if d.activity != nil {
		d.activity("asks.action.unused", actionUnusedLine(answeringTitle, askingTitle, asks.ActionApprovalTitle(*c.Action)),
			map[string]string{"question": c.Record.ID, "kind": c.Action.Kind.String(), "tool": c.Action.Tool})
	}
}

// openChat is the live inbox of one chat of application for account.
func (d *applicationDirectory) openChat(ctx context.Context, account, application, contextName string) (nativeInbox, bool) {
	if !d.lockRead(ctx) {
		return nativeInbox{}, false
	}
	defer d.mu.RUnlock()
	if d.nativeInboxes == nil || d.nativeInboxes.closed {
		return nativeInbox{}, false
	}
	row := d.nativeInboxes.rows[application+"\x00"+contextName]
	if row == nil || row.application != application || row.subject.Account != account || !d.nativeInboxLiveLocked(row, d.now()) {
		return nativeInbox{}, false
	}
	return *row, true
}

// wakeCandidate is the chat told of an action approval from the asking
// chat: of the open chats that sent the asking chat a message, the one that
// sent last and may answer now. withoutPair sets the person's pair rule
// aside, to find the chat the pair question is about. A chat whose helper
// is reconnecting after a restart, or whose helpers were not all read,
// holds its place: no chat is chosen until it is open or closed.
func (a *runtimeAsks) wakeCandidate(ctx context.Context, asking nativeInbox, askingContext string, withoutPair bool) (nativeInbox, actionAnswerFacts, bool) {
	row, facts, ok, _ := a.wakeCandidateOrWait(ctx, asking, askingContext, withoutPair)
	return row, facts, ok
}

// wakeCandidateOrWait is wakeCandidate that also reports a place held by a
// reconnecting chat.
func (a *runtimeAsks) wakeCandidateOrWait(ctx context.Context, asking nativeInbox, askingContext string, withoutPair bool) (nativeInbox, actionAnswerFacts, bool, bool) {
	d := a.rights.applications
	if d == nil || a.rights.messageThreads == nil {
		return nativeInbox{}, actionAnswerFacts{}, false, false
	}
	account := asking.subject.Account
	peers, err := a.rights.messageThreads(ctx, account, messageChat{Program: "app:" + asking.application, Context: askingContext})
	if err != nil {
		return nativeInbox{}, actionAnswerFacts{}, false, false
	}
	var row nativeInbox
	var facts actionAnswerFacts
	reconnecting := false
	_, ok := wakingChat(asking.application, peers, func(application, contextName string) bool {
		candidate, open := d.openChat(ctx, account, application, contextName)
		if !open {
			if waits, err := d.chatReconnecting(ctx, application, contextName, time.Time{}); waits || err != nil {
				reconnecting = true
				return true
			}
			return false
		}
		f, err := a.answerFacts(ctx, candidate, asking, askingContext)
		if err != nil {
			return false
		}
		cause := actionAnswerCause(f)
		if cause == "" || withoutPair && cause == causeNotAllowedYet {
			row, facts = candidate, f
			return true
		}
		return false
	})
	if reconnecting {
		return nativeInbox{}, actionAnswerFacts{}, false, true
	}
	return row, facts, ok, false
}

// wakingChat is the first eligible peer of the asking app's chat, by when
// it last sent the asking chat a message. A peer that never sent it one is
// no candidate, so the asking app's own messages choose nobody. Equal times
// order by program and chat, so exactly one chat is chosen.
func wakingChat(askingApplication string, peers []messageThreadPeer, eligible func(application, contextName string) bool) (messageThreadPeer, bool) {
	peers = slices.Clone(peers)
	slices.SortStableFunc(peers, func(x, y messageThreadPeer) int {
		return cmp.Or(cmp.Compare(y.Sent, x.Sent), cmp.Compare(x.Program, y.Program), cmp.Compare(x.Context, y.Context))
	})
	for _, p := range peers {
		application, ok := strings.CutPrefix(p.Program, "app:")
		if p.Sent > 0 && ok && application != askingApplication && eligible(application, p.Context) {
			return p, true
		}
	}
	return messageThreadPeer{}, false
}

// approvalWakePrefix marks the wake key of a turn OpenAbstractions started
// for an action approval: the prefix and the approval's ID.
const approvalWakePrefix = "approval:"

const (
	approvalOfferLife  = time.Hour
	approvalOfferLimit = 256
)

// approvalOffers are the approvals the runtime told each chat of, so a
// turn that chat starts for one is known as OpenAbstractions' own, and the
// chats each approval's waiting record stands in.
type approvalOffers struct {
	mu    sync.Mutex
	rows  map[string]time.Time
	chats map[string][]approvalChat
}

// approvalChat is one chat an approval was offered to: the account, the
// answering app and chat, and the asking app.
type approvalChat struct{ account, application, context, asking string }

// offer records that chat was told of approval id. It reports whether chat
// is the first chat told of it.
func (o *approvalOffers) offer(chat approvalChat, id string, now time.Time) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.rows == nil {
		o.rows = map[string]time.Time{}
	}
	if o.chats == nil {
		o.chats = map[string][]approvalChat{}
	}
	for key, at := range o.rows {
		if now.Sub(at) >= approvalOfferLife || now.Before(at) {
			delete(o.rows, key)
		}
	}
	for id, chats := range o.chats {
		o.chats[id] = slices.DeleteFunc(chats, func(c approvalChat) bool {
			_, held := o.rows[c.application+"\x00"+c.context+"\x00"+id]
			return !held
		})
		if len(o.chats[id]) == 0 {
			delete(o.chats, id)
		}
	}
	if len(o.rows) >= approvalOfferLimit {
		oldest, first := "", time.Time{}
		for key, at := range o.rows {
			if oldest == "" || at.Before(first) {
				oldest, first = key, at
			}
		}
		delete(o.rows, oldest)
	}
	o.rows[chat.application+"\x00"+chat.context+"\x00"+id] = now
	first := len(o.chats[id]) == 0
	if !slices.Contains(o.chats[id], chat) {
		o.chats[id] = append(o.chats[id], chat)
	}
	return first
}

// end takes the chats approval id was offered to out of the list and
// answers them.
func (o *approvalOffers) end(id string) []approvalChat {
	o.mu.Lock()
	defer o.mu.Unlock()
	chats := o.chats[id]
	delete(o.chats, id)
	return chats
}

// endApprovalOffers ends the waiting record of approval id with state in
// every chat it was offered to, except the chat named by except.
func (a *runtimeAsks) endApprovalOffers(ctx context.Context, id, state string, except approvalChat) {
	d := a.rights.applications
	if d == nil {
		return
	}
	for _, chat := range d.approvalOffers.end(id) {
		if chat.application == except.application && chat.context == except.context {
			continue
		}
		inbox := nativeInbox{application: chat.application, subject: rwire.Subject{Account: chat.account}}
		a.approvalRecord(ctx, inbox, chat.context, chat.asking, id, state)
	}
}

// endApprovalOffersWhenDue ends the waiting records of approval id as
// expired once the approval stops waiting, within the runtime's life. An
// approval answered before then has no records left to end.
func (a *runtimeAsks) endApprovalOffersWhenDue(ctx context.Context, id string) {
	d := a.rights.applications
	if a.book == nil || d == nil {
		return
	}
	until, found, err := a.book.ChoicePendingUntil(id)
	if err != nil || !found {
		return
	}
	life := context.WithoutCancel(ctx)
	if d.pendingLife != nil {
		life = d.pendingLife
	}
	go func() {
		due := time.NewTimer(time.Until(time.UnixMilli(until)))
		defer due.Stop()
		select {
		case <-due.C:
			a.endApprovalOffers(life, id, serviceEventStateExpired, approvalChat{})
		case <-life.Done():
		}
	}()
}

func (o *approvalOffers) offered(application, contextName, id string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	_, ok := o.rows[application+"\x00"+contextName+"\x00"+id]
	return ok
}

// askerDisplayTitle is the name a person reads for the app that asked c
// when its chat is not known: the display title of its program's
// registration, else the asker the question recorded.
func (d *applicationDirectory) askerDisplayTitle(ctx context.Context, c asks.ChoiceCandidate) string {
	if title, err := d.applicationTitleForProgram(ctx, c.AskerProgram); err == nil && title != "" {
		return truncateTitle(title)
	}
	return c.Record.Asker
}

// refusedDecision reports an evaluated policy decision that is not a permit.
func refusedDecision(outcome rwire.DecisionOutcome) bool {
	return enforce.Evaluated(outcome) && outcome != rwire.DecisionOutcomePermitted
}

// approvalRecord puts the approval's current state into the answering
// chat's inbox. from is the asking app.
func (a *runtimeAsks) approvalRecord(ctx context.Context, answering nativeInbox, answeringContext, askingApplication, id, state string) {
	if a.rights.serviceEvent == nil || askingApplication == "" || len(id) > 128 {
		return
	}
	a.rights.serviceEvent(ctx, answering.subject.Account, answering.application, answeringContext, "app:"+askingApplication, msg.ServiceEvent{Service: serviceEventAsks, Subject: id, State: state})
}
