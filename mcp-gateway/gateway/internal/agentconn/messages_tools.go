package agentconn

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	asksclient "github.com/openabstractions/abstraction-asks/go/client"
	"github.com/openabstractions/abstraction-asks/go/heldaction"
	chatpresence "github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/presence"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	askswire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	facade "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-facade/go/grants"
	"github.com/openabstractions/abstraction-identity/listen"
	jobwire "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
	rightswire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/nativecli"
)

type nativeMessages interface {
	Prepare(string, string, wire.PrepareRequest) (wire.PrepareResult, error)
	Reply(string, string, string, string) (wire.SendResult, error)
	InboxOpen(string, string, string) (wire.InboxChange, error)
	InboxOpenChat(string, string, string, wire.ChatBinding) (wire.ChatInboxChange, error)
	InboxesList(wire.InboxQuery) (wire.InboxPage, error)
	InboxesForPerson(string) (wire.InboxPage, error)
	Send(string, string, wire.SendRequest) (wire.SendResult, error)
	SendChat(string, string, wire.ChatSendRequest) (wire.SendResult, error)
	Wait(string, string, wire.View, string, string, int64) (wire.Page, error)
	TurnWake(string, string, string) (wire.TurnWakeResult, error)
	PersonTurn(string, string) (wire.TurnWakeResult, error)
}
type messagesClientFactory func(context.Context) (nativeMessages, error)

// messagesWatchBudget is the ordinary Messages Watch operation budget. It
// covers resolution and transport around the bounded receiver wait.
const messagesWatchBudget = 35 * time.Second

func (b *messagesBackend) ModelsConnect(ctx context.Context, in gateway.ModelsConnectInput) (gateway.ModelsConnectOutput, error) {
	owner, ok := b.Backend.(gateway.ModelsConnectBackend)
	if !ok {
		return gateway.ModelsConnectOutput{Outcome: "unavailable", Reason: "provider_setup_unsupported"}, nil
	}
	return owner.ModelsConnect(ctx, in)
}

func (b *messagesBackend) JobsFollowWork(ctx context.Context, id jobwire.RequestIdentity, after string, waitMS int64) (jobwire.WorkObservation, error) {
	owner, ok := b.Backend.(interface {
		JobsFollowWork(context.Context, jobwire.RequestIdentity, string, int64) (jobwire.WorkObservation, error)
	})
	if !ok {
		return jobwire.WorkObservation{Outcome: jobwire.WorkObservationOutcomeUnsupported, Mechanism: jobwire.WorkObservationMechanismPolled}, nil
	}
	return owner.JobsFollowWork(ctx, id, after, waitMS)
}

// LogsFollow preserves the caller-bound reader on a kept agent connection,
// and reads the runtime's own records, which the logging service decides for
// this connection's enrolled agent. Application log targets never reach the
// wrapped backend from this route.
func (b *messagesBackend) LogsFollow(ctx context.Context, in gateway.LogsFollowInput) (gateway.LogsFollowOutput, error) {
	if in.App != "" || in.About != "my_requests" && !in.Runtime {
		return gateway.LogsFollowOutput{Outcome: "not_permitted", Records: []any{}, Message: "This agent connection can follow records about its own requests, with about my_requests, and OpenAbstractions' own records, with runtime."}, nil
	}
	owner, ok := b.Backend.(gateway.LogsBackend)
	if !ok {
		return gateway.LogsFollowOutput{Outcome: "unavailable", Records: []any{}, Message: "OpenAbstractions could not open this agent's request logs."}, nil
	}
	return owner.LogsFollow(ctx, in)
}

// GenerateImage makes the picture through the same native backend, under
// this agent connection's admitted identity.
func (b *messagesBackend) GenerateImage(ctx context.Context, in gateway.ImageInput) (gateway.ImageOutput, error) {
	owner, ok := b.Backend.(gateway.ImageBackend)
	if !ok {
		return gateway.ImageOutput{}, errors.New("gateway: pictures unavailable on this connection")
	}
	return owner.GenerateImage(ctx, in)
}

// ServesPictures forwards the quiet session-start read of the picture policy.
// A backend that cannot say lists the picture tool.
func (b *messagesBackend) ServesPictures(ctx context.Context) (bool, error) {
	owner, ok := b.Backend.(interface {
		ServesPictures(context.Context) (bool, error)
	})
	if !ok {
		return true, nil
	}
	return owner.ServesPictures(ctx)
}

// FollowStatus keeps the runtime's job cursor and wait on the agent connection.
func (b *messagesBackend) FollowStatus(ctx context.Context, in gateway.JobHandleInput, after string, wait time.Duration) (gateway.JobStatusOutput, string, bool, error) {
	if owner, ok := b.Backend.(interface {
		FollowStatus(context.Context, gateway.JobHandleInput, string, time.Duration) (gateway.JobStatusOutput, string, bool, error)
	}); ok {
		return owner.FollowStatus(ctx, in, after, wait)
	}
	// An absent cursor keeps the original one-shot Status for other backends.
	out, err := b.Backend.Status(ctx, in)
	return out, "", err == nil, err
}

// VideoModel forwards the quiet read of the person's video model, so
// oa_video_generate without model reaches it through this connection (R35:
// without it every call answered "Name a video model").
func (b *messagesBackend) VideoModel(ctx context.Context) (string, string, error) {
	owner, ok := b.Backend.(interface {
		VideoModel(context.Context) (string, string, error)
	})
	if !ok {
		return "", "", errors.New("gateway: this connection reads no video model; name one with model")
	}
	return owner.VideoModel(ctx)
}

// One live association shares this owner between explicit status changes and
// admission renewal. It holds no durable state or identity authority.
type messagesInboxStatus struct {
	// refusedReason is the reason word of the last recorded inbox answer.
	refusedReason  string
	routingMu      sync.Mutex
	routingBound   bool
	routingChanged chan struct{}
	// titleChanged asks the presence to open the inbox again with the
	// chat's current title.
	titleChanged       chan struct{}
	chatReceiver       bool
	chatSource         bool
	chatID             string
	chatSourceInstance func() string
	chatSourceProof    func(context.Context) (nativeMessages, func(), wire.Outcome, error)
	chatSourceClient   func(context.Context) (nativeMessages, func(), wire.Outcome, error)
	chatSourceContext  string
	chatTitle          string
	chatLaunch         *wire.ChatLaunch
	chatPredecessor    string
	mu                 sync.Mutex
	confirmed          string
	unknown            bool
	renewalUnknown     bool
	pending            string
	pendingInstance    string
	watchHealth        string
	renewalPending     string
	admission          *agentToolAdmission
	// connecting is the sentence tools answer while the chat waits for the
	// runtime to name its app, or "".
	connecting atomic.Pointer[string]
	// readmitted runs when the connection is admitted again.
	readmitted atomic.Pointer[func(bool)]
	recovery   agentRuntimeRecovery
	// An authenticated migration retires this receiver and starts a fresh one.
	admittedRuntime      uint64
	authorizeChatReplace func(string, string) bool
	chatReplaced         chan struct{}
	// Canonical admission follows the retained source across a runtime change.
	chatSourceAdmission *agentToolAdmission
	// openSeq numbers each open; recordedSeq is the latest whose answer is
	// recorded in the fields above. gate admits one open at a time.
	openSeq, recordedSeq uint64
	gate                 chan struct{}
	// wakeOpens counts wake status opens running in the background.
	wakeOpens sync.WaitGroup

	// instance is the current presence instance. Re-admission in place keeps
	// the context and replaces the instance; every call re-derives it here.
	instanceMu sync.Mutex
	instance   string
}

// The named source interface opts into separate receiving advertisement. It
// retains ordinary native source ownership and grants no authority.
func (s *messagesInboxStatus) receivingPresence() ([]facade.ApplicationInterface, <-chan struct{}) {
	if s == nil {
		return nil, nil
	}
	s.routingMu.Lock()
	defer s.routingMu.Unlock()
	if s.routingChanged == nil {
		s.routingChanged = make(chan struct{}, 1)
	}
	return nil, s.routingChanged
}

func (s *messagesInboxStatus) receivingBinding(bound bool) {
	if s == nil {
		return
	}
	s.routingMu.Lock()
	defer s.routingMu.Unlock()
	if s.routingChanged == nil {
		s.routingChanged = make(chan struct{}, 1)
	}
	if s.routingBound == bound {
		return
	}
	s.routingBound = bound
	select {
	case s.routingChanged <- struct{}{}:
	default:
	}
}

func (s *messagesInboxStatus) setInstance(instance string) {
	if s == nil {
		return
	}
	s.instanceMu.Lock()
	previous := s.instance
	s.instance = instance
	s.instanceMu.Unlock()
	if hook := s.readmitted.Load(); hook != nil && previous != instance {
		(*hook)(previous == "")
	}
}

// onReadmitted runs hook each time the connection is admitted under a new
// instance; first is set for the first admission.
func (s *messagesInboxStatus) onReadmitted(hook func(first bool)) {
	if s != nil && hook != nil {
		s.readmitted.Store(&hook)
	}
}

func (s *messagesInboxStatus) currentInstance() string {
	if s == nil {
		return ""
	}
	s.instanceMu.Lock()
	defer s.instanceMu.Unlock()
	return s.instance
}

// inboxInstance is the connection's current presence instance.
func (b *messagesBackend) inboxInstance() string {
	if current := b.status.currentInstance(); current != "" {
		return current
	}
	return b.instance
}

// errMessagesInboxStatusUnknown asks for an explicit Open reconciliation (gateway/presence).
var errMessagesInboxStatusUnknown = chatpresence.ErrStatusUnknown

func (s *messagesInboxStatus) open(c nativeMessages, instance, contextName string, requested *string) (wire.InboxChange, error) {
	return s.openContext(context.Background(), c, instance, contextName, requested)
}

func (s *messagesInboxStatus) recordChatOpenOutcome(outcome wire.Outcome) {
	if s != nil && outcome == wire.OutcomeEnded {
		s.admission.Refuse(&chatpresence.InboxOutcomeError{Outcome: outcome}, true)
	}
}

func (s *messagesInboxStatus) openGate() chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gate == nil {
		s.gate = make(chan struct{}, 1)
	}
	return s.gate
}

func (s *messagesInboxStatus) openContext(ctx context.Context, c nativeMessages, instance, contextName string, requested *string) (wire.InboxChange, error) {
	if s == nil {
		value := ""
		if requested != nil {
			value = *requested
		}
		return c.InboxOpen(instance, contextName, value)
	}
	if s.chatReceiver && (s.chatSourceClient != nil || s.chatSourceProof != nil) {
		// The source admission is the renewal's own proof (beforeAnnounce);
		// InboxOpenChat checks the source again in the runtime.
		source := s.chatSourceClient
		if source == nil {
			source = s.chatSourceProof
		}
		sourceClient, finish, outcome, err := source(ctx)
		defer finish()
		if err != nil || outcome != wire.OutcomeOpened {
			if err == nil {
				s.recordChatOpenOutcome(outcome)
			}
			return wire.InboxChange{Outcome: outcome}, err
		}
		c = sourceClient
	}
	if err := ctx.Err(); err != nil {
		return wire.InboxChange{}, err
	}
	// Opens run one at a time, in the order the runtime applies them, so a
	// person's explicit Open and its reconciliation are never overtaken by a
	// renewal. The gate waits only as long as this call's own deadline. mu
	// guards the status fields only and is never held across the runtime
	// call, so recording watch health or a wake status never waits for one.
	gate := s.openGate()
	select {
	case gate <- struct{}{}:
	case <-ctx.Done():
		return wire.InboxChange{}, ctx.Err()
	}
	defer func() { <-gate }()
	s.mu.Lock()
	// A lost explicit Open blocks changes to its own lease until reconciled.
	// A fresh Announce can reopen the chat with its last confirmed status.
	if s.unknown && !s.renewalUnknown && s.pendingInstance == instance && (requested == nil || *requested != s.pending) {
		s.mu.Unlock()
		return wire.InboxChange{Outcome: wire.OutcomeUnknown}, errMessagesInboxStatusUnknown
	}
	s.openSeq++
	seq := s.openSeq
	base := s.confirmed
	if requested != nil {
		base = *requested
	}
	value := messagesWatchHealthStatus(base, s.watchHealth)
	if requested == nil && s.unknown && s.renewalUnknown {
		value = s.renewalPending
	}
	s.mu.Unlock()
	var out wire.InboxChange
	var err error
	var runtimeGeneration uint64
	if s.recovery != nil && s.chatReceiver {
		runtimeGeneration = s.recovery.generation()
	}
	s.routingMu.Lock()
	typed := s.chatSource
	claim := wire.ChatBinding{ChatID: s.chatID, ChatTitle: s.chatTitle}
	predecessor := s.chatPredecessor
	if s.chatLaunch != nil {
		copy := *s.chatLaunch
		claim.Launch = &copy
	}
	sourceContext := contextName
	if s.chatReceiver {
		sourceContext = s.chatSourceContext
	}
	if s.chatSourceInstance != nil {
		claim.SourceInstance = s.chatSourceInstance()
	}
	s.routingMu.Unlock()
	if typed {
		if client, ok := c.(interface {
			InboxOpenChat(string, string, string, wire.ChatBinding) (wire.ChatInboxChange, error)
		}); ok {
			var opened wire.ChatInboxChange
			// A transport, decode or service error is a loss; the outcome
			// carries the runtime's enrollment verdict.
			opened, err = openChatInbox(client, instance, sourceContext, value, claim, predecessor)
			if err == nil && (opened.Outcome == wire.OutcomeOpened || opened.Outcome == wire.OutcomePage) {
				expectedContext := ""
				if s.chatReceiver {
					expectedContext = contextName
				}
				if opened.Context != expectedContext {
					if ctx.Err() == nil && s.acceptLegacyReplacement(expectedContext, opened, runtimeGeneration) {
						err := &chatpresence.TerminalError{Cause: errAgentChatLegacyReplaced}
						close(s.chatReplaced)
						s.admission.Refuse(err, true)
						return wire.InboxChange{Outcome: wire.OutcomeUnavailable}, err
					}
					err := &chatpresence.TerminalError{Cause: chatpresence.ErrContextChanged}
					s.admission.Refuse(err, true)
					return wire.InboxChange{Outcome: wire.OutcomeUnavailable}, err
				}
			}
			out = wire.InboxChange{Outcome: opened.Outcome, Revision: opened.Revision, Holder: opened.Holder, OpenedUnixMs: opened.OpenedUnixMs, Reason: opened.Reason}
			if err == nil {
				s.recordChatOpenOutcome(opened.Outcome)
			}
		} else {
			return wire.InboxChange{}, errors.New("typed chat inbox unavailable; update integration")
		}
	} else {
		out, err = c.InboxOpen(instance, contextName, value)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if seq < s.recordedSeq {
		// A later open already recorded its answer.
		return out, err
	}
	s.recordedSeq = seq
	if err == nil {
		s.refusedReason = out.Reason
	}
	if err != nil || out.Outcome == wire.OutcomeUnknown {
		s.unknown = true
		s.renewalUnknown = requested == nil
		if requested == nil {
			s.renewalPending = value
		}
		if requested != nil {
			s.pending = *requested
			s.pendingInstance = instance
		}
	}
	if err == nil && out.Outcome == wire.OutcomeOpened {
		s.admittedRuntime = max(s.admittedRuntime, runtimeGeneration)
		s.confirmed = base
		s.unknown = false
		s.renewalUnknown = false
		s.pending = ""
		s.pendingInstance = ""
		s.renewalPending = ""
	}
	return out, err
}

func (s *messagesInboxStatus) acceptLegacyReplacement(old string, opened wire.ChatInboxChange, generation uint64) bool {
	if s.authorizeChatReplace == nil || opened.Outcome != wire.OutcomePage || opened.Context == "" ||
		opened.Context != nativecli.LegacyChatReplacement(old) {
		return false
	}
	s.mu.Lock()
	advanced := s.admittedRuntime > 0 && generation > s.admittedRuntime
	s.mu.Unlock()
	return advanced && s.authorizeChatReplace(old, opened.Context)
}

type messagesBackend struct {
	gateway.Backend
	// agentNames names the agent apps the runtime listed for this caller.
	agentNames *liveAgentNames
	// turnWords holds the names the words of the current woken turn
	// resolved to.
	turnWords                          turnReceivers
	application, instance, contextName string
	// hostToolsOpen is set when the host program's own tools stay open in
	// a woken turn: a refusal then says OA limits only its own tools.
	hostToolsOpen atomic.Bool
	// hostReservesWakes is set when the host starts the chat's woken turns
	// and reserves their wakes itself: a model's watch reserves none.
	hostReservesWakes atomic.Bool
	// waitPointers, when set and true, gives this chat's wake pointers the
	// oa_messages_wait form, which host pieces of an earlier release
	// accept. A plug sets it while its chat runs under an earlier start.
	waitPointers *atomic.Bool
	// named is the chat's app once the runtime names it; until then the
	// chat routes under application.
	named          atomic.Pointer[string]
	native         messagesClientFactory
	headerSessions headersSessionFactory
	openHeaders    func(context.Context) (*listen.FrameSession, error)
	status         *messagesInboxStatus
	requestAccess  func(context.Context, askswire.PermissionIntent) (askswire.PermissionObservation, error)
	permission     func(context.Context) (*askswire.PermissionApplicationClient, error)
	checkAccess    func(context.Context, string) (askswire.PermissionObservation, error)
	responder      func(context.Context) (gateway.AsksResponder, error)
	// heldActions raises this chat's stopped tool calls as action approvals.
	heldActions   *heldaction.Helper
	approvalWakes approvalWakes
	// approvalTurn is set while the chat's current turn is one
	// OpenAbstractions started for an action approval.
	approvalTurn atomic.Bool
	// noTurnActivity is set when the runtime answered TurnActivity with
	// unknown_method; the connection then states no activity.
	noTurnActivity  atomic.Bool
	asksAccess      func(context.Context) (string, error)
	chatMu          sync.Mutex
	chatContext     string
	chatReplacement string
	chatID          string
	chatLaunch      *wire.ChatLaunch
	chatPredecessor string
	chatReceiver    *messagesBackend
	// chatBound is closed and replaced each time a chat receiver is set; a
	// tool call that arrived before the host bound its chat waits on it.
	chatBound    chan struct{}
	requireChat  bool
	chatPresence func(context.Context, string, *messagesInboxStatus, func(string), bool) error
	wakeConfirm  func(context.Context, string) (string, bool, error)
	wakeReserve  func(context.Context, string) (string, error)
	wakePointer  func(context.Context, string, string) (string, error)
	// wakeHeld reports a keyless host's pointer queued to it and not yet read
	// with its ticket.
	wakeHeld func(context.Context) (bool, error)
	// wakeIssued reports a keyless host's ticket this helper's wake tickets
	// handed to the host for this chat's thread.
	wakeIssued func(context.Context, string) (bool, error)
	// unanswered holds the body pages the runtime answered to this process
	// after the caller had cancelled its Wait. The runtime counts such a page
	// read by this process and commits it at the process's next Wait on that
	// inbox, so that Wait returns it first. A chat receiver shares its
	// launcher's book: a renewed instance or a rebuilt receiver of the same
	// chat is the same process to the runtime. Set once under chatMu.
	unanswered *messagesUnansweredPages
	// adapter holds the host adapter's key; a chat receiver shares its
	// launcher's (messages_adapter.go).
	adapter *messagesAdapter
	// chatLifetime ends when this chat receiver is released.
	chatLifetime context.Context
	// parked ends this receiver's parked long watch, under parkedMu; a new
	// long watch ends the earlier one.
	parkedMu sync.Mutex
	parked   *parkedSlot
	// replyOnly marks a turn another agent's message started (S5 ruling,
	// 2026-11-22); a chat receiver shares its launcher's (messages_reply_only.go).
	replyOnly       *gateway.ReplyOnlyTurn
	replyRefusalMu  sync.Mutex
	replyRefusalRow int
	// decideFullTools decides this program's own full-tools rule on a sender.
	decideFullTools func(context.Context, string) (rightswire.Decision, error)
}

var _ gateway.AgentBackend = (*messagesBackend)(nil)

func (b *messagesBackend) MessagesContext() string {
	b.chatMu.Lock()
	defer b.chatMu.Unlock()
	if b.requireChat && b.chatContext != "" {
		return b.chatContext
	}
	return b.contextName
}

func newMessagesBackendWithStatus(base gateway.Backend, machine *client.Machine, application, instance, contextName string, status *messagesInboxStatus) (gateway.Backend, error) {
	if machine == nil {
		return nil, errors.New("messages: native machine required")
	}
	supervised := status != nil && status.admission != nil
	b, err := bindMessagesBackendStatus(base, application, instance, contextName, nativeMessagesFactory(machine), supervised)
	if err == nil && status != nil {
		b.(*messagesBackend).status = status
	}
	if err == nil {
		owned := b.(*messagesBackend)
		owned.headerSessions = newHeadersSessionFactory(machine)
		owned.openHeaders = func(ctx context.Context) (*listen.FrameSession, error) {
			transport, err := nativeMessagesTransport(ctx, machine)
			if err != nil {
				return nil, err
			}
			return transport.OpenSession(ctx)
		}
		owned.chatPresence = func(ctx context.Context, contextName string, status *messagesInboxStatus, ready func(string), readmit bool) error {
			return runNativeAgentPresenceAttempt(ctx, machine, owned.app(), contextName, ready, status, readmit)
		}
		owned.asksAccess = asksWatchAccess(machine)
		launcherHeld()
		owned.heldActions = heldaction.New(lazyChoices{resolve: func(ctx context.Context) (*asksclient.ChoiceClient, error) {
			return machine.ResolveAsksApplicationV2(ctx, client.Requirements{Scope: client.ScopeLocal})
		}})
		owned.responder = func(ctx context.Context) (gateway.AsksResponder, error) {
			c, err := machine.ResolveAsksResponder(ctx, client.Requirements{Scope: client.ScopeLocal})
			if err != nil {
				return nil, err
			}
			return c.WithContext(ctx), nil
		}
		owned.permission = func(ctx context.Context) (*askswire.PermissionApplicationClient, error) {
			return machine.ResolveAsksPermission(ctx, client.Requirements{Scope: client.ScopeLocal})
		}
		owned.decideFullTools = func(ctx context.Context, resource string) (rightswire.Decision, error) {
			rights, err := machine.ResolveRightsAuthorization(ctx, client.Requirements{Scope: client.ScopeLocal})
			if err != nil {
				return rightswire.Decision{}, err
			}
			return rights.DecideContext(ctx, grants.ApplicationMessageFullToolsAction, resource)
		}
		owned.checkAccess = func(ctx context.Context, receiver string) (askswire.PermissionObservation, error) {
			return owned.checkMessageAccess(ctx, receiver, owned.resolveMessageReceiver, func(ctx context.Context, resource string) (rightswire.Decision, error) {
				rights, err := machine.ResolveRightsAuthorization(ctx, client.Requirements{Scope: client.ScopeLocal})
				if err != nil {
					return rightswire.Decision{}, err
				}
				return rights.DecideContext(ctx, grants.ApplicationMessageAction, resource)
			})
		}
	}
	return b, err
}

func (b *messagesBackend) AsksResponder(ctx context.Context) (gateway.AsksResponder, error) {
	if b.responder == nil {
		return nil, errors.New("asks: native responder unavailable")
	}
	return b.responder(ctx)
}

func (b *messagesBackend) AwaitPermissionQuestions(ctx context.Context, ids []string) (string, error) {
	call, done, admitted := b.BeginNativeTool(ctx, "oa_asks_watch")
	defer done()
	if !admitted {
		return "waiting", nil
	}
	if waiter, ok := b.Backend.(gateway.PermissionQuestionBackend); ok {
		return waiter.AwaitPermissionQuestions(call, ids)
	}
	return "waiting", nil
}

func (b *messagesBackend) checkMessageAccess(ctx context.Context, receiver string,
	resolve func(context.Context, string, string) (string, string, error),
	decide func(context.Context, string) (rightswire.Decision, error),
) (askswire.PermissionObservation, error) {
	resolved, _, err := resolve(ctx, receiver, "")
	if ctx.Err() != nil {
		return askswire.PermissionObservation{}, ctx.Err()
	}
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return askswire.PermissionObservation{}, err
	case errors.Is(err, errMessageReceiverNotListed):
		return askswire.PermissionObservation{Outcome: askswire.PermissionOutcomePending}, nil
	case err != nil:
		return askswire.PermissionObservation{Outcome: askswire.PermissionOutcomeUnavailable}, nil
	}
	decision, err := decide(ctx, "app:"+resolved)
	if err != nil {
		return askswire.PermissionObservation{}, err
	}
	return b.confirmMessageAccess(ctx, resolved, decision)
}

func (b *messagesBackend) confirmMessageAccess(ctx context.Context, receiver string, decision rightswire.Decision) (askswire.PermissionObservation, error) {
	switch decision.Outcome {
	case rightswire.DecisionOutcomeDenied:
		return askswire.PermissionObservation{Outcome: askswire.PermissionOutcomeDenied, PolicyRevision: decision.PolicyRevision}, nil
	case rightswire.DecisionOutcomeNotGranted:
		return askswire.PermissionObservation{Outcome: askswire.PermissionOutcomePending}, nil
	case rightswire.DecisionOutcomePermitted:
		if decision.PolicyRevision == "" {
			return askswire.PermissionObservation{Outcome: askswire.PermissionOutcomeUnavailable}, nil
		}
		// The enforcing inbox owner rechecks both native parties and current
		// permission. A rule or an Allow answer alone proves no live receiver.
		c, err := b.native(ctx)
		if err != nil {
			return askswire.PermissionObservation{}, err
		}
		cursor := ""
		relisted := false
		for {
			page, err := c.InboxesList(wire.InboxQuery{Cursor: cursor})
			if err != nil {
				return askswire.PermissionObservation{}, err
			}
			if page.Outcome == wire.OutcomeGap {
				// The listing changed between the runtime's two reads, as the
				// rule just saved changes it (journey J-MSG, 2026-11-10: the
				// first listing after the Allow answered gap). The listing
				// is read again from its start, once.
				if relisted {
					return askswire.PermissionObservation{Outcome: askswire.PermissionOutcomePending}, nil
				}
				relisted = true
				cursor = ""
				continue
			}
			if page.Outcome != wire.OutcomePage {
				return askswire.PermissionObservation{Outcome: askswire.PermissionOutcomeUnavailable}, nil
			}
			// Inbox row presence proves a permitted receiver; needs_permission grants no access.
			// The caller's own row proves nothing: for a same-app direction
			// it has the receiver's program.
			for _, inbox := range page.Inboxes {
				if inbox.Program == "app:"+receiver && (inbox.Mine == nil || !*inbox.Mine) {
					return askswire.PermissionObservation{Outcome: askswire.PermissionOutcomePermitted, PolicyRevision: decision.PolicyRevision}, nil
				}
			}
			// A counted chat proves a permitted receiver as a listed row does.
			for _, other := range page.OtherChats {
				if other.Program == "app:"+receiver {
					return askswire.PermissionObservation{Outcome: askswire.PermissionOutcomePermitted, PolicyRevision: decision.PolicyRevision}, nil
				}
			}
			if page.Cursor == "" {
				break
			}
			cursor = page.Cursor
		}
		// Saved but the receiver has no live inbox now: pending with the
		// policy revision that witnesses the saved rule.
		return askswire.PermissionObservation{Outcome: askswire.PermissionOutcomePending, PolicyRevision: decision.PolicyRevision}, nil
	default:
		return askswire.PermissionObservation{Outcome: askswire.PermissionOutcomeUnavailable}, nil
	}
}

func messageAccessRequestKey(contextName string, digest [32]byte) string {
	return "message-access:" + base64.RawURLEncoding.EncodeToString([]byte(contextName)) + ":" + hex.EncodeToString(digest[:12])
}

// messageAccessAdmissionBudget bounds the native Request and its renewals.
const messageAccessAdmissionBudget = 2 * time.Minute

// messageAccessRenewals bounds fresh questions after changed parties within one call.
const messageAccessRenewals = 3

// MessagesRequestAccess never reports a recorded Allow as an answer: only a
// saved and confirmed permission reads permitted. Observe holds an Allow as
// pending until its rule stands (ASK-A15); the same receiver and key observe
// that question again.
func (b *messagesBackend) MessagesRequestAccess(ctx context.Context, in gateway.MessagesAccessInput) (askswire.PermissionObservation, error) {
	out, _, err := b.MessagesRequestAccessReport(ctx, in)
	return out, err
}

// MessagesRequestAccessReport also returns the sentence for the person when
// the permission is saved but the receiver's chat is not open: the rule is in
// force and the receiver reads its messages when its chat is next open.
func (b *messagesBackend) MessagesRequestAccessReport(ctx context.Context, in gateway.MessagesAccessInput) (askswire.PermissionObservation, string, error) {
	saved := ""
	// The word is resolved once; every later step uses the resolved name.
	resolved := gateway.ResolvedReceiver(ctx, b, in.Receiver)
	if strings.HasPrefix(strings.TrimSpace(in.Receiver), "app:") {
		in.Receiver = "app:" + resolved
	} else {
		in.Receiver = resolved
	}
	out, err := b.requestMessageAccess(ctx, in, &saved)
	if err != nil || out.Outcome == askswire.PermissionOutcomePermitted || out.Outcome == askswire.PermissionOutcomeDenied {
		return out, "", err
	}
	if saved != "" {
		receiver := receiverText(b, resolved)
		return askswire.PermissionObservation{Outcome: askswire.PermissionOutcomePermitted, PolicyRevision: saved},
			b.selfTitleText(ctx) + " can send messages to " + receiver + ". " + receiver + " reads them when its chat is open.", nil
	}
	if out.Outcome == askswire.PermissionOutcomeAnswered && out.Answer != nil && out.Answer.Option == "allow" {
		return askswire.PermissionObservation{Outcome: askswire.PermissionOutcomeUnavailable}, "", nil
	}
	return out, "", nil
}

func (b *messagesBackend) requestMessageAccess(ctx context.Context, in gateway.MessagesAccessInput, saved *string) (askswire.PermissionObservation, error) {
	// in.Receiver holds the name the word resolved to.
	receiver := strings.TrimSpace(in.Receiver)
	in.Receiver = strings.TrimPrefix(receiver, "app:")
	confirmationReceiver := in.Receiver
	if strings.HasPrefix(receiver, "app:") {
		confirmationReceiver = receiver
	}
	unchecked, err := json.Marshal(map[string]string{"name": in.Receiver})
	if _, invalid := grants.DecodeNamedApplicationTarget(unchecked); err != nil || invalid != nil || !asks.ValidRequestKey(in.IdempotencyKey) {
		return askswire.PermissionObservation{Outcome: askswire.PermissionOutcomeInvalid}, nil
	}
	raw := applications.EncodeNamedApplicationTarget(&applications.NamedApplicationTarget{Name: in.Receiver})
	if b.requestAccess == nil && b.permission == nil {
		return askswire.PermissionObservation{Outcome: askswire.PermissionOutcomeUnavailable}, nil
	}
	key := sha256.Sum256([]byte(b.contextName + "\x00" + in.IdempotencyKey))
	selection := rightswire.PermissionSelection{Permission: rightswire.PermissionKey{Action: grants.ApplicationMessageAction, ResourceProfile: grants.AgentMessageResourceProfile}, Selector: rightswire.ResourceSelector{Kind: rightswire.ResourceSelectorKindOne, Target: raw}}
	intent := askswire.PermissionIntent{Selection: &selection, RequestKey: messageAccessRequestKey(b.contextName, key)}
	if b.permission == nil {
		return b.requestAccess(ctx, intent)
	}
	admission, cancelAdmission := context.WithTimeout(ctx, messageAccessAdmissionBudget)
	defer cancelAdmission()
	permission, err := b.permission(admission)
	if err != nil {
		return askswire.PermissionObservation{}, err
	}
	out, err := permission.WithContext(admission).Request(intent) // Admit exactly once.
	// A conflict means this key's recorded question names parties that have
	// since changed, as after an OA connector update; that answer decides
	// nothing about the current parties. Continue under a key derived from
	// the same idempotency_key, so the person is asked afresh and a repeated
	// call reconciles with that same question.
	for renewal := 1; err == nil && out.Outcome == askswire.PermissionOutcomeConflict && renewal <= messageAccessRenewals; renewal++ {
		renewed := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%s\x00renewal-%d", b.contextName, in.IdempotencyKey, renewal)))
		intent.RequestKey = messageAccessRequestKey(b.contextName, renewed)
		out, err = permission.WithContext(admission).Request(intent)
	}
	if err != nil {
		return out, err
	}
	allowed := func(o askswire.PermissionObservation) bool {
		return o.Outcome == askswire.PermissionOutcomeAnswered && o.Answer != nil && o.Answer.Option == "allow"
	}
	recorded := out
	if allowed(out) {
		if b.checkAccess == nil {
			return recorded, nil
		}
		current, checkErr := b.checkAccess(ctx, confirmationReceiver)
		if checkErr != nil {
			if errors.Is(checkErr, context.DeadlineExceeded) {
				return recorded, nil
			}
			return askswire.PermissionObservation{}, checkErr
		}
		if current.Outcome == askswire.PermissionOutcomePermitted {
			return current, nil
		}
		if current.Outcome == askswire.PermissionOutcomePending && current.PolicyRevision != "" {
			*saved = current.PolicyRevision
		}
		return recorded, nil
	}
	if out.Outcome == askswire.PermissionOutcomePending {
		return out, nil
	}
	// fallback is the result when the confirmation finds no live receiver.
	// A policy witness alone proves no live receiver, so a permitted
	// observation without one reads unavailable. An Allow read as answered
	// comes from a runtime whose Observe returns it before its rule stands.
	fallback := out
	switch {
	case out.Outcome == askswire.PermissionOutcomePermitted:
		fallback = askswire.PermissionObservation{Outcome: askswire.PermissionOutcomeUnavailable}
	case allowed(out):
	default:
		return out, nil
	}
	if b.checkAccess == nil {
		return fallback, nil
	}
	// One enforcing read decides, within the caller's budget.
	current, err := b.checkAccess(ctx, confirmationReceiver)
	if ctx.Err() != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return fallback, nil
		}
		return fallback, ctx.Err()
	}
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return fallback, nil
		}
		return askswire.PermissionObservation{}, err
	}
	switch current.Outcome {
	case askswire.PermissionOutcomePending:
		// A policy revision witnesses a saved rule whose receiver has no
		// live inbox now; the caller reports that the receiver reads its
		// messages when its chat is open.
		if current.PolicyRevision != "" {
			*saved = current.PolicyRevision
		}
		return fallback, nil
	case askswire.PermissionOutcomeUnavailable:
		return fallback, nil
	}
	return current, nil
}
func nativeMessagesFactory(machine *client.Machine) messagesClientFactory {
	return func(ctx context.Context) (nativeMessages, error) {
		transport, err := nativeMessagesTransport(ctx, machine)
		if err != nil {
			return nil, err
		}
		return newNativeMessagesClient(ctx, transport), nil
	}
}

func nativeMessagesTransport(ctx context.Context, machine *client.Machine) (listen.FrameClient, error) {
	if machine == nil {
		return listen.FrameClient{}, errors.New("messages: native machine required")
	}
	binding, err := machine.ResolveService(ctx, client.MessagesContract, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		return listen.FrameClient{}, err
	}
	return binding.Transport().WithDefaults(0, 1<<20), nil
}
func bindMessagesBackend(base gateway.Backend, application, instance, contextName string, native messagesClientFactory) (gateway.Backend, error) {
	return bindMessagesBackendStatus(base, application, instance, contextName, native, false)
}

// A supervised connection binds before its first admission: its instance is
// the presence owner's current one, and its admission gate refuses every tool
// until that owner confirms an opened inbox.
// connectingDetail is the sentence tools answer while the chat waits for
// its app, or "".
func (s *messagesInboxStatus) connectingDetail() string {
	if s == nil {
		return ""
	}
	if d := s.connecting.Load(); d != nil {
		return *d
	}
	return ""
}

func (s *messagesInboxStatus) setConnecting(detail string) { s.connecting.Store(&detail) }

// app is the chat's app name.
func (b *messagesBackend) app() string {
	if n := b.named.Load(); n != nil {
		return *n
	}
	return b.application
}

// nameApp records the app the runtime registered for this chat's program.
func (b *messagesBackend) nameApp(name string) { b.named.Store(&name) }

func bindMessagesBackendStatus(base gateway.Backend, application, instance, contextName string, native messagesClientFactory, supervised bool) (gateway.Backend, error) {
	if base == nil || application == "" || instance == "" && !supervised || contextName == "" || native == nil {
		return nil, errors.New("messages: opened native association required")
	}
	return &messagesBackend{Backend: base, application: application, instance: instance, contextName: contextName, native: native, status: new(messagesInboxStatus), replyOnly: new(gateway.ReplyOnlyTurn), agentNames: newLiveAgentNames()}, nil
}
func (b *messagesBackend) MessagesInboxOpen(ctx context.Context, in gateway.MessagesOpenInput) (wire.InboxChange, error) {
	if receiver, ok := b.chatBoundBackend(ctx); !ok {
		b.tellInboxUnavailable("this chat's receiver has not opened at the runtime")
		return wire.InboxChange{Outcome: wire.OutcomeUnavailable}, nil
	} else if receiver != b {
		return receiver.MessagesInboxOpen(ctx, in)
	}
	if in.Context == "" {
		in.Context = b.contextName
	}
	if in.Context != b.contextName {
		return wire.InboxChange{Outcome: wire.OutcomeInvalid}, nil
	}
	var generation uint64
	if b.status != nil {
		generation = b.status.admission.Version()
	}
	c, err := b.native(ctx)
	if err != nil {
		if b.status != nil {
			b.status.admission.SetReady(false)
		}
		b.tellInboxUnavailable("no runtime connection: " + err.Error())
		return wire.InboxChange{Outcome: wire.OutcomeUnavailable}, nil
	}
	out, err := b.status.openContext(ctx, c, b.inboxInstance(), b.contextName, &in.Status)
	if err == nil && out.Outcome == wire.OutcomeUnavailable {
		b.tellInboxUnavailable("the runtime answered unavailable")
	} else if err == nil && out.Outcome == wire.OutcomeOpened {
		b.tellInboxUnavailable("")
	}
	if b.status != nil && b.status.admission != nil {
		if err != nil || out.Outcome == wire.OutcomeUnknown || out.Outcome == wire.OutcomeUnavailable {
			b.status.admission.SetReady(false)
		} else if out.Outcome == wire.OutcomeOpened && ctx.Err() == nil {
			deadline := b.status.admission.Snapshot().Deadline
			b.status.admission.ConfirmVersion(deadline, generation)
		} else if out.Outcome == wire.OutcomeForbidden || out.Outcome == wire.OutcomeHeld {
			b.status.admission.Lose(fmt.Errorf("agent explicit inbox open: %w", &chatpresence.InboxOutcomeError{Outcome: out.Outcome}))
		}
	}
	if err == nil && out.Outcome == wire.OutcomeForbidden && out.Reason == appNotTurnedOnReason {
		// The app is not turned on in this account: the chat waits for Turn
		// on and continues by itself.
		out = wire.InboxChange{Outcome: wire.OutcomeUnavailable}
	}
	if err != nil {
		// The cause of a failed call goes to this server's log.
		if !errors.Is(err, errMessagesInboxStatusUnknown) {
			messageReplyCause("InboxOpen", err)
		}
		return wire.InboxChange{Outcome: wire.OutcomeUnknown}, nil
	}
	return out, nil
}

func (b *messagesBackend) MessagesInboxesList(ctx context.Context, in gateway.MessagesListInput) (wire.InboxPage, error) {
	c, err := b.native(ctx)
	if err != nil {
		return wire.InboxPage{Outcome: wire.OutcomeUnavailable}, nil
	}
	query := wire.InboxQuery{Cursor: in.Cursor, PeerKey: in.PeerKey, Receiver: in.Receiver}
	out, err := c.InboxesList(query)
	// A first page whose two runtime reads differ, as when an instance of
	// an app registers between them, answers gap: the listing is read again
	// from its start, as the receiver walk does.
	for restarts := 0; err == nil && in.Cursor == "" && out.Outcome == wire.OutcomeGap && restarts < 3 && ctx.Err() == nil; restarts++ {
		out, err = c.InboxesList(query)
	}
	if err != nil {
		return wire.InboxPage{Outcome: wire.OutcomeUnknown, Inboxes: []wire.Inbox{}, Reason: messageReplyCause("InboxesList", err)}, nil
	}
	return out, nil
}
func (b *messagesBackend) MessagesSend(ctx context.Context, in gateway.MessagesSendInput) (wire.SendResult, error) {
	// Validate the plain adapter object with the generated wire grammar before
	// resolving a native sender. A local codec refusal proves no dispatch.
	native := in
	native.Urgent = false
	raw, err := json.Marshal(native)
	if err != nil {
		return wire.SendResult{Outcome: wire.OutcomeInvalid}, nil
	}
	request, err := wire.DecodeSendRequest(raw)
	if err != nil {
		return wire.SendResult{Outcome: wire.OutcomeInvalid, Reason: messageSendShapeReason(in)}, nil
	}
	// A reply-only turn sends only to its sender's chat in that thread, now
	// that the exact chat is known (S5 ruling, 2026-11-22).
	if reason := b.replyOnlySendRefusal(ctx, in); reason != "" {
		return wire.SendResult{Outcome: wire.OutcomeForbidden, Reason: reason}, nil
	}
	ctx, cancel, ok := messagesEffectContext(ctx)
	defer cancel()
	if !ok {
		return wire.SendResult{Outcome: wire.OutcomeUnavailable}, nil
	}
	c, err := b.native(ctx)
	if err != nil {
		return wire.SendResult{Outcome: wire.OutcomeUnavailable}, nil
	}
	// Exactly one call. Transport errors never prove absence of acceptance.
	var out wire.SendResult
	b.chatMu.Lock()
	required, returnContext, chatID := b.requireChat, b.chatContext, b.chatID
	if b.chatReplacement != "" && b.chatReplacement != returnContext {
		returnContext = ""
	}
	b.chatMu.Unlock()
	if required && (returnContext != "" || chatID != "") {
		chat, ok := c.(interface {
			SendChat(string, string, wire.ChatSendRequest) (wire.SendResult, error)
		})
		if !ok || returnContext == "" {
			return wire.SendResult{Outcome: wire.OutcomeUnavailable, Reason: "chat_route_unavailable"}, nil
		}
		out, err = b.messagesReadmitted(func(instance string) (wire.SendResult, error) {
			return chat.SendChat(instance, b.contextName, wire.ChatSendRequest{Request: *request, ReturnContext: returnContext})
		})
	} else {
		out, err = b.messagesReadmitted(func(instance string) (wire.SendResult, error) {
			return c.Send(instance, b.contextName, *request)
		})
	}
	if err != nil {
		if required {
			cause := messageReplyCause("SendChat", err)
			if cause == "dispatch_unknown_method" || cause == "dispatch_unknown_version" || cause == "dispatch_unknown_service" {
				return wire.SendResult{Outcome: wire.OutcomeUnavailable, Reason: cause}, nil
			}
			return wire.SendResult{Outcome: wire.OutcomeUnknown, Reason: cause}, nil
		}
		return wire.SendResult{Outcome: wire.OutcomeUnknown, Reason: messageReplyCause("Send", err)}, nil
	}
	return out, nil
}
func (b *messagesBackend) MessagesWait(ctx context.Context, in gateway.MessagesWaitInput) (wire.Page, error) {
	if receiver, ok := b.chatBoundBackend(ctx); !ok {
		return wire.Page{Outcome: wire.OutcomeUnavailable, Messages: []wire.Message{}, Headers: []wire.Header{}}, nil
	} else if receiver != b {
		return receiver.MessagesWait(ctx, in)
	}
	if in.WaitMs < 0 || in.WaitMs > 30000 || in.WakeTicket != "" && !validWakeTicket(in.WakeTicket) {
		return wire.Page{Outcome: wire.OutcomeInvalid}, nil
	}
	c, err := b.native(ctx)
	if err != nil {
		return wire.Page{Outcome: wire.OutcomeUnavailable}, nil
	}
	instance := b.inboxInstance()
	out, replayed := b.unansweredPages().take(b.contextName, in.After)
	if !replayed {
		out, err = c.Wait(instance, b.contextName, wire.ViewBody, in.After, "", in.WaitMs)
		if err != nil {
			// Page carries no reason; the cause goes to this server's log.
			messageReplyCause("Wait", err)
			return wire.Page{Outcome: wire.OutcomeUnknown}, nil
		}
	}
	// The runtime has recorded this page as read by this process, and the
	// caller that cancelled will never see it: the next Wait returns it.
	held := ctx.Err() != nil && (out.Outcome == wire.OutcomePage || out.Outcome == wire.OutcomeGap) && len(out.Messages) > 0
	if held {
		b.unansweredPages().hold(b.contextName, out)
	}
	// A page larger than the host's result limit is handed out in parts:
	// the leading messages that fit, at least one, under the previous
	// cursor, with the rest kept for the next read. Only the last part is
	// a hand-out of the page.
	part := false
	if !held {
		out, part = b.pagePart(ctx, out, in.After)
	}
	// A successor that takes this connection acknowledges the page the
	// host was shown with its first read, as this process's next read would.
	// A page the host never saw is offered again.
	if out.Outcome == wire.OutcomePage || out.Outcome == wire.OutcomeGap {
		shown := ""
		if !held && !part && len(out.Messages) > 0 {
			shown = out.Cursor
		}
		currentProcessAgentStdio().notePage(b.contextName, shown)
	}
	// A gap carries the live page and settles a wake as a page does
	// (architect ruling 2026-11-28, 5).
	if out.Outcome == wire.OutcomePage || out.Outcome == wire.OutcomeGap {
		// The chat owner's confirmation applies the host's wake ticket rules.
		b.chatMu.Lock()
		confirm := b.wakeConfirm
		b.chatMu.Unlock()
		incoming := b.incomingMessages(out.Messages)
		woken := false
		book := b.unansweredPages()
		if confirm != nil {
			if wake, confirmed, err := confirm(ctx, in.WakeTicket); err == nil && confirmed && wake != "" {
				// The turn this read belongs to was woken by that key; every
				// message it sends carries the key's chain. The key stays
				// with the inbox until the turn's end signal.
				book.beginTurn(b.contextName, wake)
				if !held && !part {
					b.turnWake(c, wake)
				}
				woken = true
			}
		}
		// Each later page with messages this turn hands out, a replayed
		// kept page included, is declared, so the runtime commits at the
		// turn's end the page the model was shown last. A kept page is no
		// hand-out.
		if wake := book.turnKey(b.contextName); !woken && wake != "" && !held && !part && len(out.Messages) > 0 {
			b.turnWake(c, wake)
		}
		// A read that a wake started marks the turn reply-only; a read inside
		// a marked turn adds what it read. A keyless host's read without its ticket
		// while the queued pointer is still held is the pointer's turn as
		// well, unless the adapter signalled the person's turn since: that
		// read answers the person's prompt, and the queued pointer keeps its
		// own turn.
		if !woken && in.WakeTicket == "" && b.replyOnly != nil && !b.replyOnly.Active() && !b.replyOnly.PersonTurn() {
			b.chatMu.Lock()
			held := b.wakeHeld
			b.chatMu.Unlock()
			if held != nil {
				woken, _ = held(ctx)
			}
		}
		// A read with a keyless host's ticket this helper handed to the host
		// started that pointer's turn, even when its slot was replaced after
		// the lease.
		if !woken && in.WakeTicket != "" {
			b.chatMu.Lock()
			issued := b.wakeIssued
			b.chatMu.Unlock()
			if issued != nil {
				woken, _ = issued(ctx, in.WakeTicket)
			}
		}
		if woken {
			b.replyOnly.Mark(nil, incoming)
		} else {
			b.replyOnly.Read(incoming)
		}
	}
	return out, nil
}

// pagePart splits page when its result is larger than the host's limit.
// It returns the leading part and true, keeping the rest in the kept-page
// book, or page and false when it fits or the host states no limit. A token
// covers at least one byte, so the limit in tokens bounds the result in
// bytes.
func (b *messagesBackend) pagePart(ctx context.Context, page wire.Page, previous string) (wire.Page, bool) {
	agent := agentFor(b.app())
	if agent == nil || agent.ResultLimit() <= 0 || len(page.Messages) < 2 || page.Outcome != wire.OutcomePage && page.Outcome != wire.OutcomeGap {
		return page, false
	}
	limit := agent.ResultLimit()
	if gateway.MessagesPageResultBytes(page) <= limit {
		return page, false
	}
	leading := func(n int) wire.Page {
		part := page
		part.Messages = page.Messages[:n:n]
		part.Cursor = previous
		return part
	}
	n := 1
	for n+1 < len(page.Messages) && gateway.MessagesPageResultBytes(leading(n+1)) <= limit {
		n++
	}
	rest := page
	rest.Messages = append([]wire.Message(nil), page.Messages[n:]...)
	b.unansweredPages().hold(b.contextName, rest)
	gateway.MarkMessagesPagePart(ctx)
	return leading(n), true
}

// messagesUnansweredPages holds, per inbox context, the page a cancelled
// Wait left. The runtime binds read state to the process and the context, so
// a held page belongs to whichever receiver of this process waits next on
// that context.
type messagesUnansweredPages struct {
	mu    sync.Mutex
	pages map[string]wire.Page
	// turns holds, per inbox context, the wake key a ticketed read
	// confirmed for the running turn.
	turns map[string]string
}

// beginTurn keeps wake as the key of contextName's running turn.
func (u *messagesUnansweredPages) beginTurn(contextName, wake string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.turns == nil {
		u.turns = map[string]string{}
	}
	u.turns[contextName] = wake
}

// turnKey is the wake key of contextName's running turn, or empty.
func (u *messagesUnansweredPages) turnKey(contextName string) string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.turns[contextName]
}

// endTurn forgets contextName's running turn at its end signal.
func (u *messagesUnansweredPages) endTurn(contextName string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	delete(u.turns, contextName)
}

// unansweredPages is the book this backend and its chat receivers share.
func (b *messagesBackend) unansweredPages() *messagesUnansweredPages {
	b.chatMu.Lock()
	defer b.chatMu.Unlock()
	if b.unanswered == nil {
		b.unanswered = &messagesUnansweredPages{pages: map[string]wire.Page{}}
	}
	return b.unanswered
}

func (u *messagesUnansweredPages) hold(contextName string, page wire.Page) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.pages[contextName] = page
}

// take returns the page a cancelled Wait left for this inbox context. A
// caller that acknowledges that page's cursor has seen it.
func (u *messagesUnansweredPages) take(contextName, after string) (wire.Page, bool) {
	u.mu.Lock()
	held, ok := u.pages[contextName]
	delete(u.pages, contextName)
	u.mu.Unlock()
	if !ok || after != "" && after == held.Cursor {
		return wire.Page{}, false
	}
	return held, true
}

// turnWake states which wake started this inbox's current turn, or ends the
// turn's chain with an empty key. A refusal or failure is logged only.
func (b *messagesBackend) turnWake(c nativeMessages, wake string) bool {
	out, err := c.TurnWake(b.inboxInstance(), b.contextName, wake)
	// The turn is an approval turn only once the runtime records it; any
	// other wake, or the turn's end, ends it.
	b.turnBackend().approvalTurn.Store(strings.HasPrefix(wake, approvalWakePrefix) && err == nil && out.Outcome == wire.OutcomePage)
	if err != nil {
		messageReplyCause("TurnWake", err)
		return false
	}
	if out.Outcome != wire.OutcomePage {
		fmt.Fprintf(messagesCauseLog, "OA_MESSAGES TurnWake %s %s\n", out.Outcome, out.Reason)
	}
	if out.Outcome == wire.OutcomePage && wake != "" {
		b.turnActivity(c, wire.ChatActivityBusy)
	}
	return out.Outcome == wire.OutcomePage
}

// turnActivity states what this inbox's chat is doing now. A runtime that
// does not know the call answers unknown_method, and the connection stops
// stating activity.
func (b *messagesBackend) turnActivity(c nativeMessages, activity wire.ChatActivity) {
	if b.noTurnActivity.Load() {
		return
	}
	stater, ok := c.(interface {
		TurnActivity(instance, sourceContext string, activity wire.ChatActivity) (wire.TurnWakeResult, error)
	})
	if !ok {
		return
	}
	out, err := stater.TurnActivity(b.inboxInstance(), b.contextName, activity)
	if err != nil {
		var service *wire.ServiceError
		var dispatch wire.DispatchError
		if errors.As(err, &service) && service.Code == wire.ServiceErrorCodeUnknownMethod ||
			errors.As(err, &dispatch) && dispatch == "unknown_method" {
			b.noTurnActivity.Store(true)
			return
		}
		messageReplyCause("TurnActivity", err)
		return
	}
	if out.Outcome != wire.OutcomePage {
		fmt.Fprintf(messagesCauseLog, "OA_MESSAGES TurnActivity %s %s\n", out.Outcome, out.Reason)
	}
}

// turnWakeBlocked states that this inbox's program could not start a turn,
// so senders read the chat as not watching until a turn starts. A runtime
// that reads no such statement leaves it to the log.
func (b *messagesBackend) turnWakeBlocked(c nativeMessages, reason wire.WakeBlocked) {
	stater, ok := c.(interface {
		TurnWakeWithBlocked(instance, sourceContext, wake string, blocked *wire.WakeBlocked) (wire.TurnWakeResult, error)
	})
	if !ok {
		return
	}
	out, err := stater.TurnWakeWithBlocked(b.inboxInstance(), b.contextName, "", &reason)
	if err != nil {
		messageReplyCause("TurnWake blocked", err)
		return
	}
	if out.Outcome != wire.OutcomePage {
		fmt.Fprintf(messagesCauseLog, "OA_MESSAGES TurnWake blocked %s %s\n", out.Outcome, out.Reason)
	}
}

func (b *messagesBackend) personTurn(c nativeMessages) {
	out, err := c.PersonTurn(b.inboxInstance(), b.contextName)
	if err != nil {
		var service *wire.ServiceError
		var dispatch wire.DispatchError
		if errors.As(err, &service) && service.Code == wire.ServiceErrorCodeUnknownMethod ||
			errors.As(err, &dispatch) && dispatch == "unknown_method" {
			return
		}
		messageReplyCause("PersonTurn", err)
		return
	}
	if out.Outcome != wire.OutcomePage {
		fmt.Fprintf(messagesCauseLog, "OA_MESSAGES PersonTurn %s %s\n", out.Outcome, out.Reason)
	}
}

// inboxUnavailableTold is the cause last logged for an unavailable inbox, so
// each cause is logged once per outage.
var inboxUnavailableTold sync.Map

// tellInboxUnavailable logs why this connection's inbox open answered
// unavailable, once per cause; an empty cause marks the inbox open again.
func (b *messagesBackend) tellInboxUnavailable(cause string) {
	key := b.application + "\x00" + b.contextName
	if cause == "" {
		inboxUnavailableTold.Delete(key)
		return
	}
	if prior, loaded := inboxUnavailableTold.Swap(key, cause); loaded && prior == cause {
		return
	}
	log.Printf("messages: inbox open answered unavailable: %s", cause)
}

// AsksChat is the chat this connection serves, the context its action
// approvals are listed and answered from: the chat a host's start bound,
// whose sends share the asking chat's thread, or else the connection's own.
func (b *messagesBackend) AsksChat() string {
	b.chatMu.Lock()
	bound := b.chatContext
	b.chatMu.Unlock()
	if bound != "" {
		return bound
	}
	return b.contextName
}
