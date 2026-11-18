package main

import (
	"context"
	"errors"
	"fmt"
	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/manifest"
	appservice "github.com/openabstractions/abstraction-facade/go/service/applications"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io/fs"
	"log"
	"log/slog"
	"strings"
	"time"
	"unicode"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	"github.com/openabstractions/abstraction-identity/fileid"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstraction-rights/go/service/enforce"
)

// closeHeldManifest releases a program image hold. A release that fails
// writes one log line naming where and why, and the caller carries on.
func closeHeldManifest(h *oasetup.HeldApplicationManifest, where string) {
	if err := h.Close(); err != nil {
		log.Printf("applications %s: release of the held program image failed: %v", where, err)
	}
}

func applicationV3Activation(out applications.ActivationOutcome, reason string) applications.ActivationResult {
	return applications.ActivationResult{Outcome: out, Reason: reason}
}

// Selection is over actual current directory leases and runtime-held channels.
// An unowned GUI is never attached, hidden, or duplicated by a new start.
func (g *applicationV3Gateway) activationSession(ctx context.Context, k *applicationV3Kept, contextName string) (*ownedApplicationSession, bool, error) {
	exited := g.retireExited(k.manifest.Name)
	if !g.directory.lock(ctx) {
		return nil, false, ctx.Err()
	}
	g.directory.expireLocked()
	withdrawn := false
	for _, b := range exited {
		if lease, found := g.directory.instances[b.instance]; found && lease.application == b.application && lease.session == b.desktop {
			g.directory.recordPresenceEndLocked(lease, applicationPresenceWithdrawn)
			g.directory.removeInstanceLocked(b.instance)
			withdrawn = true
		}
	}
	if withdrawn {
		g.directory.expireNativeInboxesLocked()
		g.directory.notifyLocked()
	}
	instances := []string{}
	for _, lease := range g.directory.instances {
		if lease.application != k.manifest.Name {
			continue
		}
		matches := contextName == ""
		for _, entry := range lease.value.Contexts {
			if entry.Name == contextName {
				matches = true
			}
		}
		if matches {
			instances = append(instances, lease.value.Instance)
		}
	}
	g.directory.unlock()
	var selected *ownedApplicationSession
	for _, instance := range instances {
		s := g.session(k.manifest.Name, instance)
		if s == nil {
			return nil, true, errors.New("owned_host")
		}
		if s.bindingValue().manifestRevision != k.revision {
			return nil, true, errors.New("revision")
		}
		if selected != nil && selected != s {
			return nil, true, errors.New("context")
		}
		selected = s
	}
	if contextName != "" && selected == nil {
		return nil, false, errors.New("context")
	}
	return selected, len(instances) > 0, nil
}

// retireExited removes the owned sessions of application whose process the
// launch owner saw exit and returns their bindings. Such a process left
// nothing running, so its presence lease ends now rather than at its deadline,
// and the next open starts the application at once after a crash.
func (g *applicationV3Gateway) retireExited(application string) []ownedApplicationBinding {
	g.mu.Lock()
	defer g.mu.Unlock()
	var exited []ownedApplicationBinding
	for key, s := range g.owned {
		b := s.bindingValue()
		if b.application != application || b.runtimeEpoch != g.epoch || !s.exited.Load() {
			continue
		}
		select {
		case <-s.done:
			delete(g.owned, key)
			if b.instance != "" {
				exited = append(exited, b)
			}
		default:
		}
	}
	return exited
}

func (g *applicationV3Gateway) beginOwnedApplication(ctx context.Context, c applicationV3Caller, k *applicationV3Kept, starter string) (*ownedApplicationSession, bool, error) {
	return g.beginOwnedApplicationAs(ctx, c.subject.Account, func() (string, bool) { return applicationSession(c.peer) }, k, starter)
}

// beginOwnedApplicationAs starts k for account in the desktop session desktop
// names. A deferred open passes the session it captured when it was asked.
// A live instance the runtime does not own refuses the start.
func (g *applicationV3Gateway) beginOwnedApplicationAs(ctx context.Context, account string, desktopOf func() (string, bool), k *applicationV3Kept, starter string) (*ownedApplicationSession, bool, error) {
	return g.beginOwnedInstance(ctx, account, desktopOf, k, starter, true)
}

// beginIntegrationHost starts an integration's HostRecipe instance, the one
// the runtime calls wake on. Each open chat of the agent program runs its own
// instance of the integration's program, which the runtime does not own; those
// leave the host instance to start.
func (g *applicationV3Gateway) beginIntegrationHost(ctx context.Context, account string, desktopOf func() (string, bool), k *applicationV3Kept) (*ownedApplicationSession, bool, error) {
	return g.beginOwnedInstance(ctx, account, desktopOf, k, "", false)
}

// heldProgramGone reports whether err proves that the held program is no
// longer the one at its path: replaced, changed, or moved with nothing there
// yet. A file that could not be read proves nothing.
func heldProgramGone(err error) bool {
	return errors.Is(err, oasetup.ErrHeldProgramReplaced) || errors.Is(err, oasetup.ErrHeldProgramChanged) || errors.Is(err, fs.ErrNotExist)
}

// retireReplacedOwned closes the runtime's own instance s, kept under key,
// whose program an update replaced, changed or moved away. Closing never ends
// a process: the old helper ends itself when its channel closes, and what it started for the
// person keeps running. A caller
// that finds s already gone leaves it to the one that took it out.
func (g *applicationV3Gateway) retireReplacedOwned(key string, s *ownedApplicationSession, cause error) {
	g.mu.Lock()
	taken := g.owned[key] == s
	if taken {
		delete(g.owned, key)
	}
	g.mu.Unlock()
	if !taken {
		return
	}
	b := s.bindingValue()
	slog.Info("applications: an update replaced the program of the runtime's own instance; its channel closes and the new program starts", "app", b.application, "pid", b.pid, "cause", cause)
	g.holdTrees([]*ownedApplicationSession{s})
	s.retire("its program was replaced")
}

func (g *applicationV3Gateway) beginOwnedInstance(ctx context.Context, account string, desktopOf func() (string, bool), k *applicationV3Kept, starter string, unownedRefuses bool) (*ownedApplicationSession, bool, error) {
start:
	for {
		g.mu.Lock()
		for key, s := range g.owned {
			b := s.bindingValue()
			if b.application == k.manifest.Name && b.manifestRevision == k.revision && b.runtimeEpoch == g.epoch {
				select {
				case <-s.done:
					// The person closed the application: its process exited and
					// nothing of it runs, so the session retires and the open
					// starts it again. A channel that ended while its process
					// may still run stays uncertain; a second start could
					// duplicate the person's window.
					if s.exited.Load() {
						delete(g.owned, key)
						continue
					}
					g.mu.Unlock()
					return nil, false, errOwnedApplicationUncertain
				default:
					g.mu.Unlock()
					// The runtime's own instance runs a program an update
					// replaced, moved aside or changed: it ends, and the start
					// below runs what is there now. A check that could not read
					// the file ends nothing; the call's own check decides.
					if err := s.guard(ctx, s.bindingValue()); heldProgramGone(err) {
						g.retireReplacedOwned(key, s, err)
						continue start
					}
					return s, false, nil
				}
			}
		}
		pending := g.starting[k.manifest.Name]
		if pending == nil {
			pending = make(chan struct{})
			if g.starting == nil {
				g.starting = map[string]chan struct{}{}
			}
			g.starting[k.manifest.Name] = pending
			g.mu.Unlock()
			defer func() { g.mu.Lock(); delete(g.starting, k.manifest.Name); close(pending); g.mu.Unlock() }()
			break
		}
		g.mu.Unlock()
		select {
		case <-pending:
		case <-ctx.Done():
			return nil, false, ctx.Err()
		}
		if !unownedRefuses {
			continue
		}
		if s, _, err := g.activationSession(ctx, k, ""); s != nil || err != nil {
			return s, false, err
		}
	}
	// Recheck after winning the start slot: a concurrent authorized request may
	// have published the existing channel while this call waited. A host start
	// reads only the owned sessions, checked under the lock that claimed the slot.
	// A copy of the app from before this runtime's start may still announce
	// itself: the start waits for it at most copyFromBeforeWait, and a
	// copy that announces answers as any copy the runtime does not own.
	if unownedRefuses {
		var s *ownedApplicationSession
		var err error
		g.directory.awaitCopyFromBefore(ctx, k.manifest.Name, k.program, func(ctx context.Context) bool {
			s, _, err = g.activationSession(ctx, k, "")
			return s != nil || err != nil
		})
		if s != nil || err != nil {
			return s, false, err
		}
	}
	desktop, ok := desktopOf()
	if !ok {
		return nil, false, errors.New("session")
	}
	if g.directory.startAttempt != nil {
		g.directory.startAttempt(k.manifest.Name, true)
	}
	hold, err := g.directory.revalidateApplicationV3(ctx, fileid.Self, k.manifest.Name, k.revision)
	if err != nil {
		return nil, false, err
	}
	// The start reads the hold as the kept registration, the way k.recheck
	// does: an entry kept under the earlier member spelling starts too.
	fresh, digest, err := g.heldDeclaration(hold, k.program)
	if err != nil {
		closeHeldManifest(hold, "activation")
		return nil, false, fmt.Errorf("manifest: %w", err)
	}
	if digest != k.digest {
		closeHeldManifest(hold, "activation")
		return nil, false, errors.New("manifest: held image declares another manifest than the kept one")
	}
	image := hold.OwnedImage()
	binding := ownedApplicationBinding{application: k.manifest.Name, account: account, desktop: desktop, runtimeEpoch: g.epoch, manifestRevision: k.revision, imageCode: applicationV3HeldKey(hold)}
	// The process lifetime guard uses its own source hold and authoritative
	// registration. It does not retain the activating RPC's temporary peer.
	authority := func(ctx context.Context, b ownedApplicationBinding) error {
		if b.runtimeEpoch != g.epoch || b.application != k.manifest.Name || b.manifestRevision != k.revision {
			return errors.New("application lifetime changed")
		}
		current, err := g.directory.revalidateApplicationV3(ctx, fileid.Self, b.application, b.manifestRevision)
		if err != nil {
			return err
		}
		defer current.Close()
		if applicationV3HeldKey(current) != b.imageCode {
			return errors.New("application image changed")
		}
		if _, now, err := g.heldDeclaration(current, k.program); err != nil || now != k.digest {
			return errors.New("application manifest changed")
		}
		return current.Recheck(ctx)
	}
	if g.start == nil {
		closeHeldManifest(hold, "activation")
		return nil, false, errors.New("owned host unavailable")
	}
	image.Env = g.directory.ownedApplicationEnvironment()
	s, err := g.start(ctx, image, binding, append([]string(nil), fresh.Host.Arguments...), authority)
	if err != nil {
		return nil, false, err
	}
	if g.recordOwnedStart(k.manifest.Name, starter, s.bindingValue()) {
		s.starter = starter
	}
	g.mu.Lock()
	if g.owned == nil {
		g.owned = map[string]*ownedApplicationSession{}
	}
	g.owned[applicationV3BodyDigest([]byte(k.manifest.Name+"\x00"+k.revision))] = s
	g.mu.Unlock()
	return s, true, nil
}

// Presence is an authenticated directory lease and owned channel association.
// The adopter's exact activation handler owns UI completion; no free-form
// interface name is promoted into a generic GUI-readiness assertion.
func (g *applicationV3Gateway) waitOwnedPresence(ctx context.Context, k *applicationV3Kept, s *ownedApplicationSession) error {
	for {
		if err := s.guard(ctx, s.bindingValue()); err != nil {
			return err
		}
		if !g.directory.lock(ctx) {
			return ctx.Err()
		}
		g.directory.expireLocked()
		b := s.bindingValue()
		lease, found := g.directory.instances[b.instance]
		ready := found && b.instance != "" && lease.application == b.application && lease.session == b.desktop
		changed := g.directory.changed
		g.directory.unlock()
		if ready {
			return nil
		}
		select {
		case <-changed:
		case <-s.done:
			return s.closedError()
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// activationOperator decides who may start or reopen a kept application
// (coordinator dispositions 2026-11-09, FAC-M32 oa_applications_open). A stored
// application.activate permit decides operator programs such as the Panel. A
// kept agent program (agentSubject) with no such rule is decided by the
// declared verb's class (FAC-M19) and its first-use question, which
// authorizationFor asks. Every other caller, and a stored deny, is refused.
func (g *applicationV3Gateway) activationOperator(ctx context.Context, c applicationV3Caller, k *applicationV3Kept) (bool, error) {
	switch g.policy.decide(ctx, c.subject, ActionApplicationActivate, "app:"+k.manifest.Name).Outcome {
	case rights.DecisionOutcomePermitted:
		return true, g.quiet(ctx, c, k, ActionApplicationActivate)
	case rights.DecisionOutcomeNotGranted:
		return false, g.activationByClass(ctx, c, k)
	case rights.DecisionOutcomeDenied:
		return false, errOpenBlocked
	}
	return false, errors.New("rights")
}

// errOpenBlocked is the person's explicit Block for this caller: a stored
// deny on application.activate or on the open verb's class. Its answer reads
// forbidden with reason blocked.
var errOpenBlocked = errors.New("blocked")

// openBlockedByRule reports a stored deny on the open verb's class for c.
func (g *applicationV3Gateway) openBlockedByRule(ctx context.Context, c applicationV3Caller, k *applicationV3Kept, verb *registrationwire.ActivationVerb) bool {
	return g.policy.decide(ctx, c.subject, "abstraction.facade/command."+verb.Class.String(), "app:"+k.manifest.Name).Outcome == rights.DecisionOutcomeDenied
}

// An open class may proceed with a permit or a missing rule, which can
// still need a person's answer. An unknown action and an explicit deny refuse.
func openClassMayProceed(outcome rights.DecisionOutcome) bool {
	if !enforce.Evaluated(outcome) {
		return false
	}
	switch outcome {
	case rights.DecisionOutcomeDenied:
		return false
	case rights.DecisionOutcomeUnknownAction:
		return false
	case rights.DecisionOutcomePermitted:
		return true
	case rights.DecisionOutcomeNotGranted:
		return true
	default:
		return false
	}
}

// activationByClass checks and rechecks a class-decided caller: the same
// caller and kept manifest, still a kept agent program, and still no stored
// deny on application.activate.
func (g *applicationV3Gateway) activationByClass(ctx context.Context, c applicationV3Caller, k *applicationV3Kept) error {
	if !c.valid(g.directory.owner) || ctx.Err() != nil {
		return errors.New("caller")
	}
	if err := k.recheck(ctx); err != nil {
		return err
	}
	if !openClassMayProceed(g.policy.decide(ctx, c.subject, ActionApplicationActivate, "app:"+k.manifest.Name).Outcome) {
		return errors.New("rights")
	}
	if agent, err := g.agentSubject(ctx, c); err != nil || !agent {
		return errors.New("rights")
	}
	return c.recheck()
}

// agentRunningInstance answers a class-decided agent's open of an application
// whose owned instance already runs (coordinator, 2026-11-09): the instance
// at once, with no question, no start and no verb delivery, since nothing
// changes on the person's desktop. A stored deny on the verb's class, or a
// verb only the person may answer, still goes through the full path.
func (g *applicationV3Gateway) agentRunningInstance(ctx context.Context, c applicationV3Caller, k *applicationV3Kept, verb *registrationwire.ActivationVerb) (string, bool) {
	if g.personOnly(ctx, c, verb.Class) {
		return "", false
	}
	if !openClassMayProceed(g.policy.decide(ctx, c.subject, "abstraction.facade/command."+verb.Class.String(), "app:"+k.manifest.Name).Outcome) {
		return "", false
	}
	s, _, err := g.activationSession(ctx, k, "")
	if err != nil || s == nil {
		return "", false
	}
	select {
	case <-s.initialized:
	default:
		return "", false
	}
	instance := s.bindingValue().instance
	if instance == "" || g.activationByClass(ctx, c, k) != nil {
		return "", false
	}
	return instance, true
}

// stoppedApplication reports that k has no live instance at all. It names no
// context, so it reveals nothing about one before authorization.
func (g *applicationV3Gateway) stoppedApplication(ctx context.Context, k *applicationV3Kept) bool {
	s, live, err := g.activationSession(ctx, k, "")
	return err == nil && s == nil && !live
}

// openAuthorization is an agent's start of a stopped application: the
// person's own once-answer "Open <app>?" (ASK-O10, FAC-M32). Its record is
// a runtime-only occurrence no answering program lists or answers, it
// writes no policy, and it shares no fingerprint with the routine
// permission question. The current activation right and the verb class's
// stored rule still decide alongside it.
func (g *applicationV3Gateway) openAuthorization(ctx context.Context, c applicationV3Caller, k *applicationV3Kept, v applicationV3Invocation, call appmodel.GatewayCall, key string, body []byte, stays bool, wait time.Duration) applicationV3ConsentResult {
	action := "abstraction.facade/command." + v.class.String()
	// classRight runs under the Book's record lock (applicationV3OneCall's
	// recheck), so it reads no Book-backed state; the kept-agent check of
	// activationByClass runs beside it, outside that lock.
	classRight := func(ctx context.Context) error {
		if !c.valid(g.directory.owner) {
			return errors.New("caller")
		}
		if err := k.recheck(ctx); err != nil {
			return err
		}
		for _, a := range []string{ActionApplicationActivate, action} {
			if !openClassMayProceed(g.policy.decide(ctx, c.subject, a, "app:"+k.manifest.Name).Outcome) {
				return errors.New("rights")
			}
		}
		return ctx.Err()
	}
	if g.activationByClass(ctx, c, k) != nil || classRight(ctx) != nil || !applicationV3OpenClass(v.class) {
		return applicationV3ConsentResult{outcome: "unavailable", reason: "rights"}
	}
	if g.asks == nil {
		return applicationV3ConsentResult{outcome: "unsupported", reason: "presenter"}
	}
	result := g.asks.applicationV3OneCall(ctx, applicationV3ConsentRequest{caller: c, application: k.manifest.Name, title: g.targetTitle(ctx, k), program: k.program, revision: k.revision, instance: call.Instance, tool: call.Tool, key: key, bodyDigest: applicationV3BodyDigest(body), method: "Activate", class: v.class, context: v.context, recheck: classRight, stays: stays, wait: wait})
	if answered := result.recheck; result.outcome == "" && answered != nil {
		result.recheck = func(ctx context.Context) error {
			if err := g.activationByClass(ctx, c, k); err != nil {
				return err
			}
			return answered(ctx)
		}
	}
	return result
}

// applicationV3AnswerWait is the longest an open call waits for the person's
// answer, the wait policy's one default (backlog/RIGHTS-FLOW.md, owner
// 2026-11-10). Within it the wait lasts as long as the caller waits
// (timeouts derive from the caller). The question itself stays up
// after the wait ends, until the person answers, for at most
// applicationV3OpenQuestionLife or until the requester's enrollment ends
// (architect ruling 2026-11-22): the call answers not_ready/consent with the
// question id and an open handle, and an Allow given later performs that
// exact open once. Tests shorten it.
var applicationV3AnswerWait = 40 * time.Second

// applicationV3OpenRefusal is an unauthorized open's answer. A wait that
// ended before the person answered reads not_ready/consent; the person's
// Not now on an open question reads forbidden/consent.
func applicationV3OpenRefusal(ctx context.Context, authorization applicationV3ConsentResult, personStart bool) applications.ActivationResult {
	if ctx.Err() != nil || authorization.reason == "gone" {
		return applicationV3Activation(applications.ActivationOutcomeNotReady, "consent")
	}
	if personStart && authorization.outcome == "refused" {
		return applicationV3Activation(applications.ActivationOutcomeForbidden, "consent")
	}
	return applicationV3Activation(applications.ActivationOutcomeForbidden, authorization.reason)
}

// activate is applications@3 Activate: open with the runtime's default wait.
// Its published answer has no place for an open question that outlives the
// call, so a parked open's question and handle reach only Open's caller.
func (g *applicationV3Gateway) activate(ctx context.Context, c applicationV3Caller, key string, request applications.ActivateRequest) applications.ActivationResult {
	return g.open(ctx, c, key, applications.OpenRequest{Request: request}).Result
}

// applicationV3Parked is the open question a call left up past its wait and
// the open handle that follows it (architect ruling 2026-11-22).
type applicationV3Parked struct{ question, handle string }

// open is applications@3 Open: Activate with the caller's own wait for the
// person's answer, answering a parked open's question and handle.
func (g *applicationV3Gateway) open(ctx context.Context, c applicationV3Caller, key string, request applications.OpenRequest) applications.OpenResult {
	refuse := func(outcome applications.ActivationOutcome, reason string) applications.OpenResult {
		return applications.OpenResult{Result: applicationV3Activation(outcome, reason)}
	}
	if !c.valid(g.directory.owner) {
		return refuse(applications.ActivationOutcomeForbidden, "caller")
	}
	k, err := g.load(ctx, c.peer, request.Request.Application)
	if err != nil {
		return refuse(applications.ActivationOutcomeUnavailable, "manifest")
	}
	defer k.close()
	request.Request.Application = k.manifest.Name
	// The caller's own wait_ms caps the wait for the person's answer
	// (architect ruling 2026-11-22); it is no part of the bound request.
	answerWait := applicationV3AnswerWait
	if request.WaitMs != nil {
		answerWait = min(answerWait, time.Duration(*request.WaitMs)*time.Millisecond)
	}
	var parked applicationV3Parked
	// The kept application's display name rides on every answer about it,
	// so an agent's sentence names the app as the person knows it.
	result := g.activateKept(ctx, c, key, request.Request, k, answerWait, &parked)
	result.Title = g.directory.keptDisplayTitle(k.manifest.Name, k.manifest.Title)
	answer := applications.OpenResult{Result: result}
	if parked.question != "" && parked.handle != "" {
		answer.Question, answer.Handle = parked.question, parked.handle
	}
	return answer
}

func (g *applicationV3Gateway) activateKept(ctx context.Context, c applicationV3Caller, key string, request applications.ActivateRequest, k *applicationV3Kept, answerWait time.Duration, parked *applicationV3Parked) (answer applications.ActivationResult) {
	refuse := applicationV3Activation
	// handle is a parked open whose Allow this call used; its state follows
	// this call's answer.
	handle := ""
	defer func() {
		if handle != "" {
			g.later.finish(handle, answer)
		}
	}()
	selectDefault := request.DefaultVerb != nil && *request.DefaultVerb
	if selectDefault && request.Verb != "" {
		return refuse(applications.ActivationOutcomeInvalid, "verb")
	}
	if request.Verb == "" {
		if !selectDefault {
			return refuse(applications.ActivationOutcomeInvalid, "missing_verb")
		}
		agent, _ := g.agentSubject(ctx, c)
		read := g.policy.decide(ctx, c.subject, "abstraction.facade/command.read", "app:"+k.manifest.Name).Outcome
		canRead := read == rights.DecisionOutcomePermitted
		if read == rights.DecisionOutcomeUnavailable || (!canRead && !agent) {
			return refuse(applications.ActivationOutcomeInvalid, "missing_verb")
		}
		verbs := g.openVerbs(ctx, c, k, agent, true)
		if len(verbs) != 1 {
			return refuse(applications.ActivationOutcomeInvalid, "missing_verb")
		}
		request.Verb = verbs[0].Name
		request.DefaultVerb = nil
	}
	// An integration's wake verbs are the runtime's own calls; public
	// Activate never delivers them.
	if isIntegrationRuntimeVerb(request.Verb) && g.directory.declaresIntegrationWake(ctx, k.manifest.Name) {
		return refuse(applications.ActivationOutcomeForbidden, "wake")
	}
	if err := manifest.ValidateApplicationActivationPayload(k.manifest, &request); err != nil {
		return refuse(applications.ActivationOutcomeInvalid, applicationV3CodecWord(err))
	}
	operator, err := g.activationOperator(ctx, c, k)
	if errors.Is(err, errOpenBlocked) {
		return refuse(applications.ActivationOutcomeForbidden, "blocked")
	}
	if err != nil {
		return refuse(applications.ActivationOutcomeForbidden, "rights")
	}
	// An operator's stored rule, or for an agent the unchanged absence of one,
	// stays true through the start and the verb's delivery.
	activationRight := func(ctx context.Context) error {
		if operator {
			return g.quiet(ctx, c, k, ActionApplicationActivate)
		}
		return g.activationByClass(ctx, c, k)
	}
	var verb *registrationwire.ActivationVerb
	for i := range k.manifest.Verbs {
		if k.manifest.Verbs[i].Name == request.Verb {
			verb = &k.manifest.Verbs[i]
			break
		}
	}
	if verb == nil {
		return refuse(applications.ActivationOutcomeInvalid, "verb")
	}
	if g.openBlockedByRule(ctx, c, k, verb) {
		return refuse(applications.ActivationOutcomeForbidden, "blocked")
	}
	// The fast path names no context: an agent's context name selects nothing
	// before it is authorized, so the answer reveals no context's existence.
	if !operator && request.Context == "" {
		if instance, running := g.agentRunningInstance(ctx, c, k, verb); running {
			return applications.ActivationResult{Outcome: applications.ActivationOutcomeReady, Instance: instance}
		}
	}
	canonical := applications.EncodeActivateRequest(&request)
	previous, token, err := g.receipts.admit(ctx, applicationV3ReceiptRequest{Scope: applicationV3ReceiptScope{Account: c.subject.Account, Program: c.subject.Program, Method: "Activate"}, Key: key, CanonicalBody: canonical, Binding: applicationV3ReceiptBinding{Application: request.Application, Manifest: k.digest, Revision: k.revision, RuntimeGeneration: g.epoch}})
	if err != nil {
		return refuse(applications.ActivationOutcomeUnavailable, "receipt")
	}
	// Every answer after admission settles the receipt with that answer, and
	// a retry with the same key replays it (applications.thrift Activate:
	// equal key/body replays). finish settles the answers from the start
	// onwards; this deferred call settles the refusals and parked opens
	// before it. An unsettled receipt stays in flight until the runtime
	// closes: its retry reads unknown/receipt, and it holds one of the
	// caller's 16 in-flight receipts.
	settled := false
	if token != nil {
		defer func() {
			if !settled {
				g.settleActivation(ctx, *token, answer, *parked)
			}
		}()
	}
	// classRight is the caller's current activation right and no stored deny
	// on the verb's class. It asks nothing.
	classRight := func(ctx context.Context) error {
		if err := activationRight(ctx); err != nil {
			return err
		}
		d := g.policy.decide(ctx, c.subject, "abstraction.facade/command."+verb.Class.String(), "app:"+request.Application)
		switch d.Outcome {
		case rights.DecisionOutcomeDenied:
			return errors.New("rights")
		case rights.DecisionOutcomeUnavailable:
			return errors.New("rights")
		}
		return nil
	}
	call := appmodel.GatewayCall{Application: request.Application, Tool: request.Verb, Arguments: appmodel.Raw(request.Payload)}
	v := applicationV3Invocation{class: verb.Class}
	var prior *applications.ActivationResult
	if token == nil {
		if previous.State != "complete" {
			return refuse(applications.ActivationOutcomeUnknown, "receipt")
		}
		var stored *applications.OpenResult
		stored, err = decodeSettledActivation(previous.Reply)
		if err == nil {
			prior = &stored.Result
		}
		if err != nil {
			return refuse(applications.ActivationOutcomeUnavailable, "receipt")
		}
		// An answer naming no instance (a refusal, a parked open, or a start
		// or delivery that ended without one) names nothing to reach. It
		// replays as it was after the quiet recheck of the caller's current
		// right, with no question. An answer naming an instance replays
		// only after the authorization below.
		if prior.Instance == "" {
			if classRight(ctx) != nil {
				return refuse(applications.ActivationOutcomeForbidden, "rights")
			}
			// A parked open replays its question and handle to Open.
			parked.question, parked.handle = stored.Question, stored.Handle
			return *prior
		}
		call.Instance = prior.Instance
		v.context = &appmodel.ContextRef{Instance: call.Instance, Context: request.Context}
	}
	// A sensitive occurrence is asked only after the actual selected instance
	// is known, so only an operator's stored lifecycle rule starts such a verb.
	sensitive := g.personOnly(ctx, c, verb.Class)
	if sensitive && !operator {
		// Its question would follow the start; an agent opens only verbs whose
		// class is decided before anything starts.
		return refuse(applications.ActivationOutcomeForbidden, "rights")
	}
	authorization := applicationV3ConsentResult{recheck: classRight}
	// personStart is true once the person's own once-answer covers this
	// agent's start: an agent never starts a stopped application under a
	// standing or answerer-written permit (coordinator, 2026-11-09).
	personStart := false
	// later is this open captured for a deferred Allow; nil when it cannot
	// outlive the call.
	var later *applicationV3PendingOpen
	// The wait for the person's answer lasts while the caller waits, within
	// applicationV3AnswerWait; the start after an Allow keeps the caller's
	// remaining budget.
	answerCtx, endAnswer := context.WithTimeout(ctx, answerWait)
	defer endAnswer()
	if !sensitive || token == nil {
		switch {
		case operator && !sensitive:
			// FAC-M32 (decisions/APP-LAUNCH-JOB.md ruling 2): a caller holding
			// application.activate, such as the Panel after the person's
			// Open, is decided by that rule alone. A stored deny on the
			// verb's class refuses; a class without a rule asks nothing.
			if authorization.recheck(ctx) != nil {
				return refuse(applications.ActivationOutcomeForbidden, "rights")
			}
		case !operator && token != nil && g.stoppedApplication(ctx, k):
			later = g.prepareOpenLater(ctx, c, k, request, verb.Class)
			if later != nil {
				// The question is asked within the caller's call; the wait for
				// its answer is answerWait, after which the open is parked.
				authorization, personStart = g.openAuthorization(ctx, c, k, v, call, key, canonical, true, answerWait), true
			} else {
				authorization, personStart = g.openAuthorization(answerCtx, c, k, v, call, key, canonical, false, answerWait), true
			}
		default:
			authorization = g.authorizationFor(answerCtx, c, k, v, call, key, canonical, token == nil, "Activate")
		}
	}
	if authorization.outcome == "pending" && later != nil {
		return g.parkOpen(later, authorization.question, parked)
	}
	if authorization.outcome == "" && !g.later.claim(authorization.question) {
		// A parked open of the same question took the person's Allow.
		return g.openTaken(authorization.question, parked)
	}
	if authorization.outcome == "" {
		handle = g.later.handleOf(authorization.question)
	}
	if authorization.outcome != "" {
		return applicationV3OpenRefusal(answerCtx, authorization, personStart)
	}
	quiet := func(ctx context.Context) error {
		if err := activationRight(ctx); err != nil {
			return err
		}
		if authorization.recheck == nil {
			return errors.New("rights")
		}
		return authorization.recheck(ctx)
	}
	if token == nil {
		if previous.State != "complete" || quiet(ctx) != nil {
			return refuse(applications.ActivationOutcomeUnknown, "receipt")
		}
		result := prior
		if result.Outcome == applications.ActivationOutcomeReady {
			s := g.session(request.Application, result.Instance)
			if s == nil || g.waitOwnedPresence(ctx, k, s) != nil {
				return refuse(applications.ActivationOutcomeUnknown, "owned_host")
			}
		}
		return *result
	}
	finish := func(result applications.ActivationResult) applications.ActivationResult {
		settled = true
		if err := g.settleActivation(ctx, *token, result, *parked); err != nil {
			return refuse(applications.ActivationOutcomeUnknown, "receipt")
		}
		if quiet(ctx) != nil {
			return refuse(applications.ActivationOutcomeUnavailable, "authority")
		}
		return result
	}
	budget, cancel := context.WithTimeout(ctx, time.Duration(k.manifest.Host.ReadinessDeadlineMs)*time.Millisecond)
	defer cancel()
	s, _, err := g.activationSession(budget, k, request.Context)
	started := false
	if err != nil {
		return finish(refuse(applications.ActivationOutcomeUnavailable, err.Error()))
	}
	if s == nil {
		if !operator && !personStart {
			// The application stopped after the earlier check: its start
			// still waits for the person's own answer while the caller
			// waits, within applicationV3AnswerWait like the first ask.
			reask, endReask := context.WithTimeout(ctx, answerWait)
			later = g.prepareOpenLater(ctx, c, k, request, verb.Class)
			if later != nil {
				authorization, personStart = g.openAuthorization(ctx, c, k, v, call, key, canonical, true, answerWait), true
			} else {
				authorization, personStart = g.openAuthorization(reask, c, k, v, call, key, canonical, false, answerWait), true
			}
			if authorization.outcome == "pending" && later != nil {
				endReask()
				return finish(g.parkOpen(later, authorization.question, parked))
			}
			if authorization.outcome == "" && !g.later.claim(authorization.question) {
				endReask()
				return finish(g.openTaken(authorization.question, parked))
			}
			if authorization.outcome == "" {
				handle = g.later.handleOf(authorization.question)
			}
			if authorization.outcome != "" {
				refusal := applicationV3OpenRefusal(reask, authorization, true)
				endReask()
				return finish(refusal)
			}
			endReask()
		}
		if quiet(budget) != nil {
			return finish(refuse(applications.ActivationOutcomeForbidden, "rights"))
		}
		starter := ""
		if !operator {
			starter = c.subject.Program
		}
		s, started, err = g.beginOwnedApplication(budget, c, k, starter)
		if err != nil {
			if g.report != nil {
				g.report(fmt.Errorf("applications@3: owned start of %q: %.256s", k.manifest.Name, err.Error()))
			}
			if errors.Is(err, errOwnedApplicationUncertain) {
				return finish(refuse(applications.ActivationOutcomeUnknown, "owned_host"))
			}
			return finish(refuse(applications.ActivationOutcomeIdentityRefused, "owned_host"))
		}
		// The current shared SDK advertises this existing MCP revision. There
		// is one initialization attempt, with no protocol retry after sending.
		if started {
			if err = s.initialize(budget, "2026-07-28"); err != nil {
				return finish(refuse(applications.ActivationOutcomeUnknown, "initialize"))
			}
		}
	}
	if err := g.waitOwnedPresence(budget, k, s); err != nil {
		return finish(refuse(applications.ActivationOutcomeNotReady, "owned_host"))
	}
	select {
	case <-s.initialized:
	case <-s.done:
		return finish(refuse(applications.ActivationOutcomeUnknown, "initialize"))
	case <-budget.Done():
		return finish(refuse(applications.ActivationOutcomeNotReady, "initialize"))
	}
	call.Instance = s.bindingValue().instance
	if sensitive {
		v.context = &appmodel.ContextRef{Instance: call.Instance, Context: request.Context}
		authorization = g.authorizationFor(budget, c, k, v, call, key, canonical, false, "Activate")
		if authorization.outcome != "" {
			return finish(refuse(applications.ActivationOutcomeForbidden, authorization.reason))
		}
	}
	text, err := s.call(budget, &call, func(raw []byte) error { _, err := appservice.ParseHostActivationResult(raw); return err }, func(ctx context.Context, _ ownedApplicationBinding, _ *appmodel.GatewayCall) error { return quiet(ctx) })
	if err != nil {
		return finish(refuse(applications.ActivationOutcomeUnknown, "activation"))
	}
	result, err := appservice.ParseHostActivationResult(text)
	if err != nil {
		return finish(refuse(applications.ActivationOutcomeUnknown, "activation"))
	}
	switch result.Outcome {
	case applications.HostActivationOutcomeRefused:
		pending := refuse(applications.ActivationOutcomeNotReady, applicationV3HostDetail("activation:refused", result.Reason))
		if strings.HasPrefix(result.Reason, "starting:") {
			pending.Instance = call.Instance
		}
		return finish(pending)
	case applications.HostActivationOutcomeUnavailable:
		return finish(refuse(applications.ActivationOutcomeUnavailable, applicationV3HostDetail("activation:unavailable", result.Reason)))
	case applications.HostActivationOutcomeApplied:
		if err := g.waitOwnedPresence(budget, k, s); err != nil {
			return finish(refuse(applications.ActivationOutcomeNotReady, "owned_host"))
		}
		return finish(applications.ActivationResult{Outcome: applications.ActivationOutcomeReady, Instance: call.Instance, Started: started})
	default:
		return finish(refuse(applications.ActivationOutcomeUnknown, "activation"))
	}
}

// applicationV3SettleWait bounds the write that settles an open's or a
// command call's receipt. The write may run after the caller left. It is the
// runtime's own record, and the caller's cancellation leaves no receipt in
// flight.
const applicationV3SettleWait = 5 * time.Second

// settleActivation records result as the answer of the open t admitted,
// with the question and handle of an open it parked, as Open answers them
// (architect ruling 2026-11-23). Activate replays the result alone.
func (g *applicationV3Gateway) settleActivation(ctx context.Context, t applicationV3ReceiptToken, result applications.ActivationResult, parked applicationV3Parked) error {
	answer := applications.OpenResult{Result: result}
	if parked.question != "" && parked.handle != "" {
		answer.Question, answer.Handle = parked.question, parked.handle
	}
	return g.settleReceipt(ctx, t, "open", applications.EncodeOpenResult(&answer), false)
}

// decodeSettledActivation reads a settled open's answer: an OpenResult, or
// the ActivationResult a runtime before Open recorded.
func decodeSettledActivation(reply []byte) (*applications.OpenResult, error) {
	if answer, err := applications.DecodeOpenResult(reply); err == nil {
		return answer, nil
	}
	result, err := applications.DecodeActivationResult(reply)
	if err != nil {
		return nil, err
	}
	return &applications.OpenResult{Result: *result}, nil
}

// settleCall records result as the answer of the command call t admitted.
// unanswered marks a result the runtime built, holding no answer of the
// application.
//
// The receipt keeps a CallWithDetailResult: Call's answer and the screened
// detail beside it, which a replay through either method returns as that
// method answers (architect ruling 2026-11-27). Without a detail its bytes
// are the CallResult's.
func (g *applicationV3Gateway) settleCall(ctx context.Context, t applicationV3ReceiptToken, result applications.CallResult, detail string, unanswered bool) error {
	return g.settleReceipt(ctx, t, "command", applications.EncodeCallWithDetailResult(&applications.CallWithDetailResult{Outcome: result.Outcome, Answer: result.Answer, Reason: result.Reason, Detail: detail}), unanswered)
}

// settleReceipt records reply as the answer of the request t admitted, in a
// write detached from the caller and bounded by applicationV3SettleWait.
// unanswered records that the runtime built reply itself. A failed write is
// reported, and the receipt then stays in flight.
func (g *applicationV3Gateway) settleReceipt(ctx context.Context, t applicationV3ReceiptToken, what string, reply []byte, unanswered bool) error {
	write, cancel := context.WithTimeout(context.WithoutCancel(ctx), applicationV3SettleWait)
	defer cancel()
	finish := g.receipts.finish
	if unanswered {
		finish = g.receipts.finishUnanswered
	}
	err := finish(write, t, reply)
	if err != nil && g.report != nil {
		g.report(fmt.Errorf("applications@3: settle %s receipt: %w", what, err))
	}
	return err
}

// applicationV3HostDetail keeps the application's own detail of a refused or
// unavailable open after the outcome word: one line of at
// most 512 characters, without controls. It is the application's text and
// stays untrusted.
func applicationV3HostDetail(word, detail string) string {
	detail = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, detail)
	detail = strings.TrimSpace(detail)
	if runes := []rune(detail); len(runes) > 512 {
		detail = string(runes[:512])
	}
	if detail == "" {
		return word
	}
	return word + ": " + detail
}
