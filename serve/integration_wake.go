package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"log"
	"slices"
	"strings"
	"sync"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/grants"
	"github.com/openabstractions/abstraction-facade/go/manifest"
	appservice "github.com/openabstractions/abstraction-facade/go/service/applications"
	"github.com/openabstractions/abstraction-identity/fileid"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// Wake through the integration. An app whose kept Panel manifest declares wake has its
// closed chats woken by the runtime through the app's own wake activation
// verb, called with a messages WakeRequest: the chat's inbox context, the
// message's wake key in that chat's inbox, the chat as the runtime keeps it,
// with its launch only while its folder is unchanged, and whether the turn
// must limit the host's own tools. The integration starts or queues the host
// turn, or answers why it cannot; its chat helper reads the pointer as its
// wake ticket, and the turn is reply-only on OA's tools. The runtime names no
// app here: the declaration, its proof and the person's choice decide. The
// host program's version is the integration's to apply.
//
// The messages start machinery stays the owner of every start: the Messages
// start setting, the sender's start permit toward the receiver, the hop
// limit, the hourly reservation and the canonical attempt record all apply
// to a wake as to a recipe start. Only the effect differs.

const (
	// integrationWakeVerb is the activation verb the runtime calls.
	integrationWakeVerb = "wake"
	// integrationWakeEndVerb is the verb the runtime calls for the end of
	// the turn its wake started.
	integrationWakeEndVerb = "wake_end"
)

// integrationRuntimeVerbs are the verbs only the runtime calls on an
// integration that declares wake; public Call and Activate refuse them.
var integrationRuntimeVerbs = []string{integrationWakeVerb, integrationWakeEndVerb}

// isIntegrationRuntimeVerb reports whether verb is one of
// integrationRuntimeVerbs.
func isIntegrationRuntimeVerb(verb string) bool {
	return slices.Contains(integrationRuntimeVerbs, verb)
}

// integrationWakeDeclaration is what the kept documents of one app say
// about wake. proven is current OA release signer proof of its image, which
// ReadPanel also requires for agent_host and box.
type integrationWakeDeclaration struct {
	// manifest is the kept application manifest, which offers the wake verb.
	manifest *registrationwire.Manifest
	panel    *registrationwire.PanelManifest
	proven   bool
	// proofUnknown is set when the proof could not be read now; the start
	// is decided again later and nobody is asked.
	proofUnknown error
	// digest binds a start permit to the kept Panel manifest it was given
	// under; a changed declaration asks again.
	digest string
	// offersWakeEnd: the kept application manifest offers wake_end, which
	// answers how the turn a wake started ended.
	offersWakeEnd bool
	// fullHostTools is the wake decision's answer for this start, set by
	// decideIntegrationWake. A declaration the decision never saw limits the
	// host's tools.
	fullHostTools bool
}

// keptIntegrationWake reads the enabled app's kept wake declaration. found
// is false for an app that declares no wake, whose kept document does not
// read, or whose kept application manifest offers no wake verb (one log line).
func (d *applicationDirectory) keptIntegrationWake(ctx context.Context, name string) (integrationWakeDeclaration, bool) {
	if !d.lockRead(ctx) {
		return integrationWakeDeclaration{}, false
	}
	v, _ := d.keptPanelLocked(name)
	var raw []byte
	var snapshot *panelAdopterSnapshot
	if v != nil && v.Wake != nil {
		raw = d.v3.files[name].Raw
		snapshot = d.panelAdopterSnapshotLocked(ctx, name)
	}
	d.mu.RUnlock()
	if v == nil || v.Wake == nil {
		return integrationWakeDeclaration{}, false
	}
	kept, offered := applicationOffersVerb(raw, integrationWakeVerb)
	if !offered {
		log.Printf("applications: %s declares wake and offers no wake verb, so it has no wake", name)
		return integrationWakeDeclaration{}, false
	}
	_, offersWakeEnd := applicationOffersVerb(raw, integrationWakeEndVerb)
	declared := integrationWakeDeclaration{manifest: kept, panel: v, digest: panelManifestDigest(v), offersWakeEnd: offersWakeEnd}
	switch err := d.provePanelAdopter(ctx, name, snapshot); {
	case err == nil:
		declared.proven = true
	case boxOwnUnread(ctx, err):
		declared.proofUnknown = err
	default:
		log.Printf("applications: %s's Panel declarations are not proven: %v", name, err)
	}
	return declared, true
}

// receiverWake is one read of a receiving app's kept wake declaration.
// declared is set when the app declares wake. none is set when the read
// found that it declares none: no registration of that name, or an enabled
// registration whose kept Panel manifest is absent or has no wake. A kept
// declaration that does not read is neither.
type receiverWake struct {
	declared *integrationWakeDeclaration
	none     bool
}

// keepsCarriedStart reports whether the start permit an update carried for
// the kept wake holds for this receiver: one that declares no wake keeps it
// for its open chat's turn start, and one that declares wake keeps it while
// its proven declaration says that its turns cannot limit the host's tools.
// A woken turn at full level runs with the host's tools unlimited.
func (w receiverWake) keepsCarriedStart() bool {
	if d := w.declared; d != nil {
		return d.proven && d.proofUnknown == nil && d.panel != nil && d.panel.Wake != nil && !d.panel.Wake.LimitsHostTools
	}
	return w.none
}

// readReceiverWake reads name's kept wake declaration once.
func (d *applicationDirectory) readReceiverWake(ctx context.Context, name string) receiverWake {
	if d == nil || !d.lockRead(ctx) {
		return receiverWake{}
	}
	none, declares := false, false
	if s := d.v3; s != nil {
		entry, registered := s.entries[name]
		f := s.files[name]
		switch {
		case !registered:
			none = true
		case entry.State != "enabled" || !entry.servesApplication(name):
		case f.Panel == nil:
			none = true
		default:
			if v, err := parseKeptPanel(f.Panel, name, f.Raw); err == nil {
				none, declares = v.Wake == nil, v.Wake != nil
			}
		}
	}
	d.mu.RUnlock()
	if !declares {
		return receiverWake{none: none}
	}
	if declared, ok := d.keptIntegrationWake(ctx, name); ok {
		return receiverWake{declared: &declared}
	}
	return receiverWake{}
}

// declaresIntegrationWake reports whether the app's wake verb is the
// runtime's own: its kept Panel manifest declares wake, an agent section or
// an agent host. It answers true when the directory or a kept Panel document
// cannot be read, so an integration whose declaration is unreadable or
// predates wake keeps its wake verb from public callers.
func (d *applicationDirectory) declaresIntegrationWake(ctx context.Context, name string) bool {
	if !d.lockRead(ctx) {
		return true
	}
	defer d.mu.RUnlock()
	v, _ := d.keptPanelLocked(name)
	if v == nil {
		return d.v3 != nil && len(d.v3.files[name].Panel) > 0
	}
	return v.Wake != nil || v.AgentHost != nil || panelHasAgentSection(v)
}

// keptIntegrationAgent reports whether the enabled app's kept Panel manifest
// declares an agent section: the app is an agent integration.
func (d *applicationDirectory) keptIntegrationAgent(ctx context.Context, name string) bool {
	if !d.lockRead(ctx) {
		return false
	}
	defer d.mu.RUnlock()
	v, _ := d.keptPanelLocked(name)
	return v != nil && panelHasAgentSection(v)
}

// applicationOffersVerb decodes a kept application manifest and reports
// whether it declares the activation verb.
func applicationOffersVerb(raw []byte, verb string) (*registrationwire.Manifest, bool) {
	current, _ := oasetup.ApplicationV3RetainedManifest(raw)
	m, err := registrationwire.DecodeManifest(current)
	if err != nil {
		return nil, false
	}
	for _, v := range m.Verbs {
		if v.Name == verb {
			return m, true
		}
	}
	return nil, false
}

// integrationInstances reaches an integration's runtime-owned instance: the
// helper image its HostRecipe starts. The applications@3 gateway serves it.
type integrationInstances interface {
	wake(ctx context.Context, account, desktop, name string, payload []byte, authority func(context.Context) error) applicationMessageStartResult
}

// integrationTurnEnds is what integrationInstances serve wake_end with: it
// reports whether the turn the wake with payload started ended with
// success. Any other answer, a failed call or an ended wait reports false.
type integrationTurnEnds interface {
	wakeEnd(ctx context.Context, account, desktop, name string, payload []byte) bool
}

func (h *applicationsHost) integrationInstances() integrationInstances {
	if h.integrations != nil {
		return h.integrations
	}
	if h.v3 == nil {
		return nil
	}
	return h.v3
}

// integrationWakeStates remembers the last wake decision for each receiving
// app and sending agent, for the send receipt and one log line per state.
type integrationWakeStates struct {
	mu   sync.Mutex
	rows map[string]integrationWakeState
}

type integrationWakeState struct {
	on, limitHostTools bool
	state              string
}

func (s *integrationWakeStates) record(name, sender string, v integrationWakeState) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rows == nil {
		s.rows = map[string]integrationWakeState{}
	}
	key := name + "\x00" + sender
	prior, seen := s.rows[key]
	s.rows[key] = v
	if !seen || prior != v {
		log.Printf("applications: %s wake for %s is %s, limit_host_tools %v", name, sender, v.state, v.limitHostTools)
	}
}

// last is the last wake decision for messages from sender to name.
func (s *integrationWakeStates) last(name, sender string) (integrationWakeState, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.rows[name+"\x00"+sender]
	return v, ok
}

// holdsReplyOnly reports whether the integration's chats can run a woken
// turn with the program's own tools held back: its proven declaration says
// limits_host_tools.
func (d *integrationWakeDeclaration) holdsReplyOnly() bool {
	return d != nil && d.proven && d.panel != nil && d.panel.Wake != nil && d.panel.Wake.LimitsHostTools
}

// decideIntegrationWake decides wake for one start and records whether the
// woken turn must limit the host's tools in target.Integration. full is the
// turn's level, which messageToolLevel gives for the earliest waiting
// message the chat can hold: full turns wake on with the tools unlimited.
// It reads no rule of its own.
func (h *applicationsHost) decideIntegrationWake(ctx context.Context, r *messageRecord, name, desktop string, target applicationMessageStartRequest, full bool) (on, askFullTools bool, err error) {
	declared := target.Integration
	if h.messageRights != nil && !h.messageRights.fullToolsReady(ctx) {
		return false, false, errors.New("the full-tools rules are being checked after a lost record")
	}
	if h.integrationInstances() == nil {
		return false, false, errors.New("applications@3 unavailable")
	}
	// The kept wakes a full-tools answer or a limiting declaration
	// replaced end here; the turn's level is full's.
	h.chatSettingsWake(ctx, r, target)
	allTools := full
	decision := manifest.DecideWake(manifest.WakeFacts{Panel: declared.panel, Proven: declared.proven, AllTools: allTools})
	declared.fullHostTools = !decision.LimitHostTools
	h.directory.integrationWakes.record(name, r.Actor.Application, integrationWakeState{on: decision.On, state: decision.State, limitHostTools: decision.LimitHostTools})
	log.Printf("messages: wake for %s from %s: %s (full tools rule %t, proven %t, limit host tools %t)", name, r.Actor.Application, decision.State, allTools, declared.proven, decision.LimitHostTools)
	return decision.On, decision.State == manifest.WakeOff && !allTools, nil
}

// chatSettingsWake reports whether a wake would run with the host's tools
// unlimited because the rule that permits r's sender to start target is the
// start rule the update carried from a 0.9.0 recipe permit whose woken turns
// kept each chat's own settings, unchanged since. It needs the receiver's
// integration to declare that it cannot limit the host's tools, and no
// full-tools rule of the sender for the receiver; a full-tools answer for
// the sender ends the kept wake, and while the integration's proven
// declaration says that it limits the host's tools, its entries are deleted.
// The wake decision calls it for those ends; the turn's level comes from
// messageToolLevel.
func (h *applicationsHost) chatSettingsWake(ctx context.Context, r *messageRecord, target applicationMessageStartRequest) bool {
	if h.messageRights == nil || h.messageRights.policy == nil || h.messageRights.kept() == nil || target.Integration == nil || !target.Integration.proven {
		return false
	}
	panel := target.Integration.panel
	if panel == nil || panel.Wake == nil {
		return false
	}
	if panel.Wake.LimitsHostTools {
		h.messageRights.keptWakes.dropFamily(messageStartFamily(target.Application))
		return false
	}
	consent, err := h.captureMessageStartConsent(ctx, r, target)
	if err != nil {
		return false
	}
	if r.Actor.Application != "" {
		receiver := rights.Subject{Account: h.directory.owner, Program: target.Descriptor.Program}
		switch h.messageRights.policy.ReadRule(receiver, grants.ApplicationMessageFullToolsAction, "app:"+r.Actor.Application).Outcome {
		case rights.RuleReadOutcomeUnknown, rights.RuleReadOutcomeExpired:
		case rights.RuleReadOutcomeFound:
			// A full-tools answer for this sender ends the kept wake.
			h.messageRights.keptWakes.drop(consent.subject, grants.ApplicationMessageStartAction, consent.resource)
			return false
		default:
			return false
		}
	}
	if h.messageRights.decide(ctx, consent.subject, grants.ApplicationMessageStartAction, consent.resource).Outcome != rights.DecisionOutcomePermitted {
		return false
	}
	return h.messageRights.keptWakes.holds(ctx, h.messageRights.policy, consent.subject, grants.ApplicationMessageStartAction, consent.resource, target.Descriptor.Program)
}

// integrationSession is the integration's runtime-owned instance, started
// through its HostRecipe when none runs. The start lasts as long as the wake's
// caller allows.
func (g *applicationV3Gateway) integrationSession(ctx context.Context, account, desktop, name string) (*applicationV3Kept, *ownedApplicationSession, func(context.Context) error, error) {
	return g.integrationSessionWithin(ctx, account, desktop, name, true)
}

// integrationSessionWithin is integrationSession; with readiness false the
// start lasts as long as the caller's own deadline allows.
func (g *applicationV3Gateway) integrationSessionWithin(ctx context.Context, account, desktop, name string, readiness bool) (*applicationV3Kept, *ownedApplicationSession, func(context.Context) error, error) {
	g.directory.followIntegrationBeforeStart(ctx, name)
	k, err := g.load(ctx, nil, name)
	if err != nil {
		return nil, nil, nil, err
	}
	if k.state != "enabled" {
		return nil, nil, nil, errors.New("integration: not enabled")
	}
	// Starting and initializing the helper last at most its declared
	// readiness deadline, as an activation's do; a progress pass carries
	// no deadline of its own.
	if readiness {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(k.manifest.Host.ReadinessDeadlineMs)*time.Millisecond)
		defer cancel()
	}
	authorize := func(ctx context.Context) error {
		held, err := g.directory.revalidateApplicationV3(ctx, fileid.Self, name, k.revision)
		if err != nil {
			return err
		}
		return held.Close()
	}
	s, started, err := g.beginIntegrationHost(ctx, account, func() (string, bool) { return desktop, desktop != "" }, k)
	if err != nil {
		return nil, nil, nil, err
	}
	if started {
		if err := s.initialize(ctx, "2026-07-28"); err != nil {
			return nil, nil, nil, err
		}
	}
	if changed := g.directory.messageChatsChanged; changed != nil && s.resourcesChanged.Load() == nil {
		notice := func() { changed(name) }
		s.resourcesChanged.CompareAndSwap(nil, &notice)
	}
	if err := g.waitOwnedPresence(ctx, k, s); err != nil {
		return nil, nil, nil, err
	}
	select {
	case <-s.initialized:
	case <-s.done:
		return nil, nil, nil, errors.New("integration: instance ended")
	case <-ctx.Done():
		return nil, nil, nil, ctx.Err()
	}
	return k, s, authorize, nil
}

// wake calls the integration's wake verb with an encoded WakeRequest, and
// rechecks authority at the call.
func (g *applicationV3Gateway) wake(ctx context.Context, account, desktop, name string, payload []byte, authority func(context.Context) error) applicationMessageStartResult {
	k, s, authorize, err := g.integrationSession(ctx, account, desktop, name)
	if err != nil {
		log.Printf("applications: %s's helper did not start for a wake: %v", name, err)
		return integrationSessionFailed(ctx, err)
	}
	// The wake verb answers within the helper's declared readiness deadline,
	// so a helper that never answers holds no other record's progress.
	pass := ctx
	ctx, cancel := context.WithTimeout(ctx, time.Duration(k.manifest.Host.ReadinessDeadlineMs)*time.Millisecond)
	defer cancel()
	call := appmodel.GatewayCall{Application: name, Instance: s.bindingValue().instance, Tool: integrationWakeVerb, Arguments: appmodel.Raw(payload)}
	host := s.bindingValue()
	text, err := s.call(ctx, &call, func(raw []byte) error { _, err := appservice.ParseHostActivationResult(raw); return err }, func(ctx context.Context, _ ownedApplicationBinding, _ *appmodel.GatewayCall) error {
		return errors.Join(authorize(ctx), authority(ctx))
	})
	if err != nil {
		out := applicationMessageStartResult{State: "unknown", Reason: "wake", HostPID: host.pid, HostStarted: host.started}
		// A wake that ran out of time failed, whether its own deadline or
		// the start's ended it; only a cancelled start (the runtime's stop)
		// leaves it unmarked.
		if !errors.Is(pass.Err(), context.Canceled) {
			out.Blocked = msg.WakeBlockedWakeFailed
		}
		return out
	}
	out := integrationWakeResult(text, call.Instance)
	out.HostPID, out.HostStarted = host.pid, host.started
	return out
}

// integrationSessionFailed is a wake whose helper OA could not start or
// reach. It says why, unless the caller's own end stopped it.
func integrationSessionFailed(ctx context.Context, err error) applicationMessageStartResult {
	// The wake request was not written yet: no turn can have started. A
	// helper that did not get ready in time is tried again soon; one that
	// is off, fails to load or ends at its start keeps the woken turn's gap.
	out := applicationMessageStartResult{State: "unknown", Reason: "owned_host"}
	if ctx.Err() == nil {
		out.Blocked = wakeBlockedBy(err)
		out.Unreached = errors.Is(err, context.DeadlineExceeded)
	}
	return out
}

// integrationWakeResult reads the helper's HostActivationResult answer:
// applied is accepted; refused and unavailable carry a WakeOutcome word, with
// :<reason> after it, in reason. Any unsupported outcome marks the chat as
// one whose program cannot start the turn; not_found:chat ends the chat's
// retained record.
func integrationWakeResult(text []byte, instance string) applicationMessageStartResult {
	result, err := appservice.ParseHostActivationResult(text)
	if err != nil {
		return applicationMessageStartResult{State: "unknown", Reason: "wake"}
	}
	if result.Outcome == applications.HostActivationOutcomeApplied {
		return applicationMessageStartResult{State: "ready", Instance: instance}
	}
	word, _, _ := strings.Cut(result.Reason, ":")
	outcome, known := msg.ParseWakeOutcome(word)
	if !known || outcome == msg.WakeOutcomeAccepted {
		log.Printf("applications: wake answered %s with reason %q, read as unavailable", result.Outcome, result.Reason)
		outcome = msg.WakeOutcomeUnavailable
	}
	_, reason, _ := strings.Cut(result.Reason, ":")
	if outcome == msg.WakeOutcomeUnavailable && reason == "busy" {
		// The program is open or runs a turn: a wait, never a try.
		return applicationMessageStartResult{State: "refused", Reason: "wake:" + outcome.String(), Busy: true}
	}
	if outcome == msg.WakeOutcomeUnavailable && reason == "not_started" {
		// No turn began: never a try, tried again after a time.
		return applicationMessageStartResult{State: "refused", Reason: "wake:" + outcome.String(), NoStart: true}
	}
	return applicationMessageStartResult{State: "refused", Reason: "wake:" + outcome.String(), Unsupported: outcome == msg.WakeOutcomeUnsupported,
		ChatGone: result.Outcome == applications.HostActivationOutcomeRefused && outcome == msg.WakeOutcomeNotFound && reason == "chat"}
}

// integrationWakeStart is the start request of an integration's wake: no
// recipe, the person's desktop session, and a fingerprint and permit name
// bound to the kept Panel manifest. Validate rereads the declaration, so a
// changed or withdrawn declaration ends the start.
func (d *applicationDirectory) integrationWakeStart(application string, declared integrationWakeDeclaration) (applicationMessageStartRequest, error) {
	session, err := d.nativeStartSession()
	if err != nil {
		return applicationMessageStartRequest{}, err
	}
	fingerprint := sha256.Sum256([]byte(integrationWakeVerb + "\x00" + application + "\x00" + declared.digest))
	declaration := declared
	return applicationMessageStartRequest{Session: session, Context: integrationWakeVerb, ProfileFingerprint: hex.EncodeToString(fingerprint[:]),
		PermitRecipe: integrationWakeVerb + ":" + declared.digest, Integration: &declaration, Validate: func(ctx context.Context) error {
			current, err := d.nativeStartSession()
			if err != nil {
				return err
			}
			now, ok := d.keptIntegrationWake(ctx, application)
			if current != session || !ok || now.digest != declared.digest {
				return errMessageStartIneligible
			}
			return ctx.Err()
		}}, nil
}

// limitsHostTools is WakeRequest.limit_host_tools for this declaration.
func (d integrationWakeDeclaration) limitsHostTools() bool { return !d.fullHostTools }

func (d *applicationDirectory) nativeStartSession() (string, error) {
	if d.messageStartSession != nil {
		return d.messageStartSession()
	}
	return messageStartNativeSession()
}

// wakeMessageReceiver is startMessageReceiver for an integration: the same
// authority recheck and hourly reservation, then the integration's wake
// verb in place of a recipe launch. The woken turn's messages carry the
// waking question's chain from the turn's TurnWake on.
func (h *applicationsHost) wakeMessageReceiver(ctx context.Context, r applicationMessageStartRequest) applicationMessageStartResult {
	d := h.directory
	refuse := func(reason string) applicationMessageStartResult {
		return applicationMessageStartResult{State: "refused", Reason: reason}
	}
	instances := h.integrationInstances()
	if instances == nil || r.Integration == nil || r.Integration.manifest == nil || !messageStartKind(r.Kind) || r.Validate == nil || r.Account != d.owner || r.Session == "" || r.Target == "" || r.ProgramKey == "" || r.Attempt == "" || r.Message == "" || r.Wake == "" {
		return refuse("binding")
	}
	// The woken chat as this runtime keeps it; its launch only while the
	// chat's folder is the same folder.
	chat, err := h.messages.wakeChat(ctx, r.Account, r.Program, r.Target)
	if err != nil {
		return refuse("chat")
	}
	// The payload is a WakeRequest the generated reader accepts before any
	// reservation.
	payload, err := encodeWakeRequest(&msg.WakeRequest{Context: r.Target, Pointer: r.Wake, Chat: *chat, LimitHostTools: r.Integration.limitsHostTools()})
	if err != nil {
		return refuse("wake_payload")
	}
	if err := d.recheckMessageStart(ctx, r); err != nil {
		return refuse("authorization")
	}
	if !d.lock(ctx) {
		return refuse("cancelled")
	}
	if d.messageContextOpenLocked(r.Application, r.Target) {
		d.unlock()
		return refuse("running")
	}
	ok, err := d.reserveMessageStartLocked(ctx, applicationMessageStartReservation{Account: r.Account, Program: r.Program, Attempt: r.Attempt, Message: r.Message}, func(legacy map[string]wire.ApplicationDescriptor) error {
		return d.messageStartBindingLocked(ctx, r, legacy)
	}, r.PerHour)
	d.unlock()
	if err != nil || !ok {
		return refuse("reservation")
	}
	authority := func(ctx context.Context) error { return d.recheckReservedMessageStart(ctx, r) }
	if err := authority(ctx); err != nil {
		return refuse("authority_changed")
	}
	result := instances.wake(ctx, r.Account, r.Session, r.Application, payload, authority)
	if result.ChatGone {
		result.GoneChat = chat.ChatID
	}
	if ends, ok := instances.(integrationTurnEnds); ok && result.State == "ready" && r.Integration.offersWakeEnd {
		result.TurnEnd = func(ctx context.Context) bool {
			return ends.wakeEnd(ctx, r.Account, r.Session, r.Application, payload)
		}
	}
	return result
}

// wakeEnd calls the integration's wake_end verb with the WakeRequest its
// wake took, beside the session's other calls, and reports whether the
// answer is applied: the turn that wake started ended with success. The
// call waits until that turn ends or ctx ends.
func (g *applicationV3Gateway) wakeEnd(ctx context.Context, account, desktop, name string, payload []byte) bool {
	_, s, authorize, err := g.integrationSession(ctx, account, desktop, name)
	if err != nil {
		log.Printf("applications: %s wake_end not asked, its helper session is not reachable: %v; the woken turn's page is offered again", name, err)
		return false
	}
	text, err := s.sideCall(ctx, integrationWakeEndVerb, payload, authorize)
	if err != nil {
		if ctx.Err() != nil {
			log.Printf("applications: %s wake_end wait ended before the turn did (%v); the woken turn's page is offered again", name, context.Cause(ctx))
		} else {
			log.Printf("applications: %s wake_end failed: %v", name, err)
		}
		return false
	}
	answer, err := appservice.ParseHostActivationResult(text)
	if err != nil {
		log.Printf("applications: %s wake_end answer unreadable: %v", name, err)
		return false
	}
	if answer.Outcome != applications.HostActivationOutcomeApplied || answer.Reason != "" {
		log.Printf("applications: %s woken turn ended %s %s", name, answer.Outcome, answer.Reason)
		return false
	}
	return true
}

// encodeWakeRequest encodes v and checks it with the generated reader.
func encodeWakeRequest(v *msg.WakeRequest) (payload []byte, err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("wake request: %v", p)
		}
	}()
	payload = msg.EncodeWakeRequest(v)
	if _, err := msg.DecodeWakeRequest(payload); err != nil {
		return nil, err
	}
	return payload, nil
}
