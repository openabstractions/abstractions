package main

import (
	"context"
	"errors"
	"fmt"
	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"log/slog"
	"slices"
	"strings"
	"sync"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	"github.com/openabstractions/abstraction-facade/go/appmodelcall"
	identity "github.com/openabstractions/abstraction-identity"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// A kept declaration copy comes from the existing registration owner. No caller
// can supply a manifest, process binding, or these composition functions.
type applicationV3Kept struct {
	manifest                  *registrationwire.Manifest
	program, revision, digest string
	keepIdentity              string
	state                     string
	live                      map[string]bool
	recheck                   func(context.Context) error
	close                     func() error
}

type applicationV3Gateway struct {
	connectUpgrade  map[string]priorConnectRegistration
	connectUpgraded sync.Map
	// chatsUnknown holds, per app, the registration revision whose
	// instance answered that it has no chats tool.
	chatsUnknown sync.Map
	mu           sync.Mutex
	directory    *applicationDirectory
	receipts     *applicationV3Receipts
	policy       *runtimeRights
	asks         *runtimeAsks
	epoch        string
	owned        map[string]*ownedApplicationSession
	// held keeps, per application, the process trees of its replaced hosts
	// (application_owned_trees.go).
	held map[string][]*heldTree
	// life is the gateway's lifetime: the runtime's own.
	life       context.Context
	starting   map[string]chan struct{}
	start      func(context.Context, oasetup.OwnedApplicationImage, ownedApplicationBinding, []string, func(context.Context, ownedApplicationBinding) error) (*ownedApplicationSession, error)
	load       func(context.Context, *identity.Peer, string) (*applicationV3Kept, error)
	list       func(context.Context, *identity.Peer) ([]*applicationV3Kept, error)
	consent    func(context.Context, applicationV3ConsentRequest) applicationV3ConsentResult
	audit      func(context.Context, appmodel.CallRecord, string) error
	auditCheck func(appmodel.CallRecord, string) error
	// report logs one bounded line for a failed owned start: the
	// application name and the error, never arguments or payloads.
	report func(error)
	// later holds agents' opens whose question outlived the call
	// (application_v3_open_later.go).
	later applicationV3OpenLater
	// noteOpen receives a deferred open's result for its requester.
	noteOpen func(applicationV3OpenOutcome)
	// pending holds Connects made before the host they name was declared.
	pending *pendingConnects
}

type applicationV3Caller struct {
	subject rights.Subject
	peer    *identity.Peer
	recheck func() error
	matcher ownedApplicationRequestMatcher
}

func (c applicationV3Caller) valid(owner string) bool {
	return c.subject.Account == owner && c.subject.Program != "" && c.peer != nil && c.recheck != nil && c.recheck() == nil
}

func (g *applicationV3Gateway) session(application, instance string) *ownedApplicationSession {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, s := range g.owned {
		b := s.bindingValue()
		if b.instance == instance && b.application == application && b.runtimeEpoch == g.epoch {
			select {
			case <-s.done:
				continue
			default:
				return s
			}
		}
	}
	return nil
}

func (g *applicationV3Gateway) invalidate(application, revision string) {
	var retired []*ownedApplicationSession
	g.mu.Lock()
	for key, s := range g.owned {
		b := s.bindingValue()
		if b.application == application && b.manifestRevision == revision {
			delete(g.owned, key)
			retired = append(retired, s)
		}
	}
	g.mu.Unlock()
	g.holdTrees(retired)
	for _, s := range retired {
		s.Close()
	}
}

// Called only after this listener's workers joined. Closing mediation never
// terminates an application process or independently accepted application job.
func (g *applicationV3Gateway) close() error {
	g.later.close()
	g.mu.Lock()
	sessions := g.owned
	g.owned = map[string]*ownedApplicationSession{}
	g.mu.Unlock()
	g.releaseAllHeld()
	var err error
	for _, s := range sessions {
		err = errors.Join(err, s.Close())
	}
	if g.receipts != nil {
		err = errors.Join(err, g.receipts.ownerClosed(context.Background(), g.receipts.owner))
	}
	return err
}

// errQuietUnavailable reports a rights decision that could not be made now,
// such as one whose caller ended first. A later request may be permitted.
var errQuietUnavailable = errors.New("rights unavailable")

// errQuietRefused reports a rights decision that was made and does not permit
// the call. errQuietNotGranted is the refusal with no stored rule behind it.
var (
	errQuietRefused    = errors.New("rights")
	errQuietNotGranted = fmt.Errorf("%w: not granted", errQuietRefused)
)

func (g *applicationV3Gateway) quiet(ctx context.Context, c applicationV3Caller, k *applicationV3Kept, action string) error {
	if !c.valid(g.directory.owner) {
		return errors.New("caller")
	}
	if ctx.Err() != nil {
		return errQuietUnavailable
	}
	if err := k.recheck(ctx); err != nil {
		return err
	}
	d := g.policy.decide(ctx, c.subject, action, "app:"+k.manifest.Name)
	if d.Outcome == rights.DecisionOutcomeUnavailable {
		return errQuietUnavailable
	}
	if d.Outcome == rights.DecisionOutcomeNotGranted {
		return errQuietNotGranted
	}
	if d.Outcome != rights.DecisionOutcomePermitted {
		return errQuietRefused
	}
	return c.recheck()
}

func (g *applicationV3Gateway) permission(ctx context.Context, c applicationV3Caller, k *applicationV3Kept, class appmodel.CommandClass, ask bool, method string) (string, string) {
	action := "abstraction.facade/command." + class.String()
	d := g.policy.decide(ctx, c.subject, action, "app:"+k.manifest.Name)
	switch d.Outcome {
	case rights.DecisionOutcomeDenied:
		return "not_permitted", ""
	case rights.DecisionOutcomeUnavailable:
		return "unavailable", "rights"
	}
	// FAC-M20 requires a fresh person-only occurrence even under a permit.
	// Persistent first-use permission is never used to substitute for it.
	if class == appmodel.CommandClassDestroy || class == appmodel.CommandClassSend {
		return "unsupported", "presenter"
	}
	if d.Outcome == rights.DecisionOutcomePermitted {
		return "", ""
	}
	if !ask {
		return "not_permitted", ""
	}
	if g.consent == nil {
		return "unsupported", "presenter"
	}
	result := g.consent(ctx, applicationV3ConsentRequest{caller: c, application: k.manifest.Name, title: g.targetTitle(ctx, k), program: k.program, revision: k.revision, class: class, method: method, recheck: func(ctx context.Context) error {
		if !c.valid(g.directory.owner) {
			return errors.New("caller")
		}
		if err := k.recheck(ctx); err != nil {
			return err
		}
		d := g.policy.decide(ctx, c.subject, action, "app:"+k.manifest.Name)
		if d.Outcome == rights.DecisionOutcomeDenied || d.Outcome == rights.DecisionOutcomeUnavailable {
			return errors.New("rights")
		}
		return ctx.Err()
	}})
	if result.outcome != "" {
		return result.outcome, result.reason
	}
	if result.recheck == nil || result.recheck(ctx) != nil {
		return "unavailable", "rights"
	}
	if err := g.quiet(ctx, c, k, action); err != nil {
		return "unavailable", "rights"
	}
	return "", ""
}

// writeAudit writes a call's audit record. The record outlives a caller that
// left, within the call's own deadline (ruling 49.2). A failed write keeps the
// call's true outcome, and an answer with no reason of its own names the
// failure as audit:failed:<cause>.
func (g *applicationV3Gateway) writeAudit(ctx context.Context, record appmodel.CallRecord, regarding string, returned *applications.CallResult) {
	if g.audit == nil {
		return
	}
	auditCtx, cancel := context.WithoutCancel(ctx), context.CancelFunc(func() {})
	if deadline, ok := ctx.Deadline(); ok {
		auditCtx, cancel = context.WithDeadline(auditCtx, deadline)
	}
	defer cancel()
	if err := g.audit(auditCtx, record, regarding); err != nil && returned.Reason == "" {
		returned.Reason = "audit:failed:" + auditFailureCause(err)
	}
}

// call routes one applications@3 Call or CallWithDetail. detail, when set,
// receives the application's sentence beside an app:
// reason, screened (CallWithDetail; architect ruling 2026-11-27, by_person
// and detail outside the published records). Call passes nil.
func (g *applicationV3Gateway) call(ctx context.Context, c applicationV3Caller, key string, call appmodel.GatewayCall, detail *string) (returned applications.CallResult) {
	// screened is the application's detail that passed the gateway's screen;
	// the receipt keeps it beside the answer, and a replay returns it.
	screened := ""
	defer func() {
		if detail != nil {
			*detail = ""
			if returned.Answer != nil && applicationV3CauseReason(applicationV3AnswerReason(returned.Answer)) {
				*detail = screened
			}
		}
	}()
	record := appmodel.CallRecord{Subject: c.subject.Program, Application: call.Application, Instance: call.Instance, Command: call.Tool, ArgumentsDigest: "sha256:" + applicationV3BodyDigest([]byte(call.Arguments))}
	regarding, gatewayReason := "", ""
	var appliedKept *applications.CallResult
	defer func() {
		if appliedKept != nil {
			applicationV3AuditAnswer(&record, *appliedKept)
		} else {
			applicationV3AuditAnswer(&record, returned)
			record.Reason = gatewayReason
			if record.Reason == "" && returned.Outcome != applications.OutcomeApplied {
				record.Reason = returned.Reason
			}
		}
		g.writeAudit(ctx, record, regarding, &returned)
	}()
	if g.audit == nil {
		return applications.CallResult{Outcome: applications.OutcomeUnavailable, Reason: "audit"}
	}
	persist := func(result applications.CallResult) applications.CallResult { return result }
	// unanswered is true while the answer is one the gateway built: a
	// refusal, or a call that ended without the application's answer.
	unanswered := false
	refuse := func(outcome, reason string, v applicationV3Invocation) applications.CallResult {
		gatewayReason, unanswered = reason, true
		answer := applicationV3Refusal(call.Tool, outcome, reason, v.context)
		if answer.Result != nil && !v.binding {
			answer.Result.IdempotencyKey = v.key
		}
		return persist(applications.CallResult{Outcome: applications.OutcomeApplied, Answer: answer})
	}
	v, err := decodeApplicationV3Invocation(call)
	if v.binding {
		class := v.class
		record.Class = &class
	}
	if err != nil {
		return refuse("invalid", applicationV3CodecWord(err), v)
	}
	// require_read_permit narrows a binding tool of class read; a command,
	// app_reveal and app_undo refuse it (FAC-M32, ruling 2026-11-26).
	quietRead := call.RequireReadPermit != nil && *call.RequireReadPermit
	if call.RequireReadPermit != nil && (!v.binding || v.class != appmodel.CommandClassRead) {
		return refuse("invalid", "require_read_permit", v)
	}
	record.Context = v.context
	record.IdempotencyKey = v.key
	record.RevisionBefore = v.revisionBefore
	if !c.valid(g.directory.owner) {
		return applications.CallResult{Outcome: applications.OutcomeForbidden, Reason: "caller"}
	}
	k, err := g.load(ctx, c.peer, call.Application)
	if err != nil {
		if errors.Is(err, errApplicationV3NotFound) {
			return refuse("not_found", "application:"+call.Application, v)
		}
		return refuse("unavailable", "manifest", v)
	}
	defer k.close()
	call.Application = k.manifest.Name
	record.Application = call.Application
	regarding = k.program
	// An integration's wake verb is the runtime's own call; public Call never
	// delivers it, even under a command of the same name.
	if !v.binding && isIntegrationRuntimeVerb(call.Tool) && g.directory.declaresIntegrationWake(ctx, k.manifest.Name) {
		return refuse("forbidden", "wake", v)
	}
	// So is an integration's chats listing.
	if !v.binding && call.Tool == integrationChatsTool && g.directory.declaresIntegrationWake(ctx, k.manifest.Name) {
		return refuse("forbidden", "chats", v)
	}
	if !v.binding {
		found := false
		for _, decl := range k.manifest.Offers.Commands {
			if decl.Name == call.Tool {
				v.class = decl.Class
				found = true
				break
			}
		}
		if !found {
			return refuse("forbidden", "manifest:"+call.Tool, v)
		}
		v.mode = appmodelcall.Mode(&call, v.class)
		if v.mode == appmodel.InvokeModePropose {
			v.class = appmodel.CommandClassPropose
		}
		class := v.class
		record.Class = &class
	}
	// Stored denial precedes liveness and all application round trips.
	action := "abstraction.facade/command." + v.class.String()
	decision := g.policy.decide(ctx, c.subject, action, "app:"+call.Application)
	if decision.Outcome == rights.DecisionOutcomeDenied {
		return refuse("not_permitted", "", v)
	}
	if decision.Outcome == rights.DecisionOutcomeUnavailable {
		return refuse("unavailable", "rights", v)
	}
	// A kept agent applies every change at the revision it read. The class is
	// the kept manifest's, so the check lists nothing and asks nothing. Other
	// callers, and an agent whose classification cannot be read, keep the
	// filled revision, sent once.
	if !v.binding && applicationV3ChangeClass(v.class) && call.ExpectedRevision == "" {
		if agent, err := g.agentSubject(ctx, c); err == nil && agent {
			return refuse("invalid", "expected_revision", v)
		}
	}
	if !k.live[call.Instance] {
		return refuse("stale", "instance:"+call.Instance, v)
	}
	// A job verb reaches only a job this caller started (FAC-M34). Another
	// caller's job and a job the instance never accepted read the same
	// gateway answer, before any question and with nothing sent.
	party := applicationV3PartyOf(c)
	if applicationV3JobVerb(call.Tool) {
		job, reason := applicationV3JobNamed(call)
		if reason != "" {
			return refuse("invalid", reason, v)
		}
		if s := g.session(call.Application, call.Instance); s == nil || !s.jobs.ownedBy(job, party) {
			return refuse("not_found", "job", v)
		}
	}
	// A key another caller sent to this instance is refused before any
	// question; the claim itself is made just before dispatch.
	callerKey := v.key != ""
	if s := g.session(call.Application, call.Instance); callerKey && s != nil && s.jobs.heldByOther(v.key, party) {
		return refuse("invalid", "idempotency_key", v)
	}
	canonical, err := appmodel.ToJSON(&call)
	if err != nil {
		return refuse("invalid", applicationV3CodecWord(err), v)
	}
	binding := applicationV3ReceiptBinding{Application: call.Application, Manifest: k.digest, Revision: k.revision, RuntimeGeneration: g.epoch, Instance: call.Instance, InnerKey: v.key}
	if v.context != nil {
		binding.InstanceEpoch = v.context.Epoch
	}
	previous, token, err := g.receipts.admit(ctx, applicationV3ReceiptRequest{Scope: applicationV3ReceiptScope{Account: c.subject.Account, Program: c.subject.Program, Method: "Call"}, Key: key, Binding: binding, CanonicalBody: canonical})
	if err != nil {
		if errors.Is(err, errApplicationV3ReceiptConflict) {
			return applications.CallResult{Outcome: applications.OutcomeConflict, Reason: "key"}
		}
		return applications.CallResult{Outcome: applications.OutcomeUnavailable, Reason: "receipt"}
	}
	if token == nil && previous.State != "complete" {
		return applications.CallResult{Outcome: applications.OutcomeUnknown, Reason: "receipt"}
	}
	var prior *applications.CallResult
	if token == nil {
		stored, err := applications.DecodeCallWithDetailResult(previous.Reply)
		if err != nil {
			return applications.CallResult{Outcome: applications.OutcomeUnavailable, Reason: "receipt"}
		}
		prior, screened = &applications.CallResult{Outcome: stored.Outcome, Answer: stored.Answer, Reason: stored.Reason}, stored.Detail
		// An answer the gateway built (a refusal, or a call that ended without
		// the application's answer) holds only the gateway's words and the
		// call's own key. It replays as it was after the quiet recheck of the
		// caller, the manifest and the class's current right, with no
		// question. An answer of the application replays only after the
		// authorization below. A stored deny was decided before admission.
		if previous.Unanswered {
			if !c.valid(g.directory.owner) || k.recheck(ctx) != nil {
				return applications.CallResult{Outcome: applications.OutcomeForbidden, Reason: "rights"}
			}
			switch g.policy.decide(ctx, c.subject, action, "app:"+call.Application).Outcome {
			case rights.DecisionOutcomeDenied, rights.DecisionOutcomeUnavailable:
				return applications.CallResult{Outcome: applications.OutcomeForbidden, Reason: "rights"}
			}
			if !v.binding && prior.Answer != nil && prior.Answer.Result != nil {
				record.IdempotencyKey = prior.Answer.Result.IdempotencyKey
			}
			return *prior
		}
	}
	asked := false
	if token != nil {
		// Every answer after admission settles the receipt with that answer,
		// and a retry with the same key replays it (applications.thrift Call:
		// equal key/body replays). persist settles the answers that pass
		// through it; this deferred call settles the others. An unsettled
		// receipt stays in flight until the runtime closes: its retry reads
		// unknown/receipt, and it holds one of the caller's 16 in-flight
		// receipts.
		settled := false
		// asked marks a call a question admitted: its stale answer is kept
		// as the answer, so the person's once yes is used up with it.
		defer func() {
			if !settled {
				// Only the gateway's own answers return without persist.
				_ = g.settleCall(ctx, *token, boundedApplicationV3CallReply(returned), "", true)
			}
		}()
		persist = func(result applications.CallResult) applications.CallResult {
			settled = true
			result = boundedApplicationV3CallReply(result)
			if !asked && applicationV3RetakesStale(v, call, result) {
				// The call applied nothing at a revision its caller did not
				// read: the same key sends it again after a fresh read.
				if err := g.receipts.release(ctx, *token); err != nil {
					return applications.CallResult{Outcome: applications.OutcomeUnknown, Reason: "receipt"}
				}
				return result
			}
			if err := g.settleCall(ctx, *token, result, screened, unanswered); err != nil {
				return applications.CallResult{Outcome: applications.OutcomeUnknown, Reason: "receipt"}
			}
			return result
		}
	}
	if token != nil && !v.binding && v.key == "" {
		// A call without a key gets a fresh one, echoed in its answer; the
		// receipt replays that answer for the same outer key (FAC-M32).
		if v.key, err = appmodelcall.NewKey(); err != nil {
			return applications.CallResult{Outcome: applications.OutcomeUnavailable, Reason: "key"}
		}
		record.IdempotencyKey = v.key
	}
	// pin is the revision a change rests on, fixed before any question: the
	// caller's own, or the context's current one for a caller that names
	// none. A question the person answers holds the call to it.
	pin := call.ExpectedRevision
	if pin == "" && token != nil && applicationV3SentOnce(v, call) {
		pin = g.pinRevision(ctx, c, k, call.Instance, v.contextName)
	}
	authorization := g.authorization(ctx, c, k, v, call, key, canonical, token == nil)
	asked = authorization.asked
	if authorization.close != nil {
		defer authorization.close()
	}
	if authorization.outcome != "" {
		return refuse(authorization.outcome, authorization.reason, v)
	}
	if authorization.recheck == nil || authorization.recheck(ctx) != nil {
		return applications.CallResult{Outcome: applications.OutcomeForbidden, Reason: "rights"}
	}
	if g.auditCheck != nil {
		prospective := record
		prospective.Outcome = "unavailable"
		prospective.ResultDigest = "sha256:" + strings.Repeat("0", 64)
		if !v.binding && prospective.Context == nil {
			prospective.Context = &appmodel.ContextRef{Instance: call.Instance, Context: strings.Repeat("c", 64), Epoch: strings.Repeat("e", 64)}
		}
		if g.auditCheck(prospective, regarding) != nil {
			return refuse("unavailable", "audit:bound", v)
		}
	}
	s := g.session(call.Application, call.Instance)
	if s == nil || s.bindingValue().manifestRevision != k.revision || s.guard(ctx, s.bindingValue()) != nil {
		return refuse("unavailable", "owned_host", v)
	}
	if token == nil {
		if !v.binding && prior.Answer != nil && prior.Answer.Result != nil {
			record.IdempotencyKey = prior.Answer.Result.IdempotencyKey
		}
		return *prior
	}
	// The description is fetched and kept only over the exact owned channel.
	description, catalogue, err := g.description(ctx, c, k, s, authorization.recheck)
	if err != nil {
		out, reason := applicationV3DescriptionFailure(err)
		return refuse(out, reason, v)
	}
	var command appmodel.CommandSpec
	if !v.binding {
		served := false
		for _, spec := range description.Commands {
			if spec.Name == call.Tool {
				served = true
				command = spec
				var declared appmodel.CommandClass
				for _, decl := range k.manifest.Offers.Commands {
					if decl.Name == call.Tool {
						declared = decl.Class
					}
				}
				if spec.Class != declared {
					return refuse("forbidden", "class:"+call.Tool, v)
				}
				if v.mode == appmodel.InvokeModePropose && !spec.Proposable && spec.Class != appmodel.CommandClassPropose {
					return refuse("unsupported", "mode", v)
				}
				if reason := appmodelcall.Check(spec.InputSchema, &call); reason != "" {
					return refuse("invalid", reason, v)
				}
			}
		}
		if !served {
			return refuse("unsupported", "served:"+call.Tool, v)
		}
	}
	if v.context != nil {
		if err := g.context(ctx, c, k, s, *v.context, authorization.recheck); err != nil {
			return refuse("stale", "context", v)
		}
	}
	// A command call is sent as the Invocation the gateway builds in the
	// context the call names, or the instance's current one, read from the
	// application's own app_contexts (FAC-M32).
	sent := call
	build := func(contextName string) (string, string) {
		entries, err := g.contexts(ctx, k, s, authorization.recheck)
		if err != nil {
			return "unavailable", "context"
		}
		entry, ok := appmodelcall.Context(entries, contextName)
		if !ok {
			if contextName == "" {
				return "not_found", "context"
			}
			return "not_found", "context:" + contextName
		}
		if authorization.asked && !v.binding && v.mode == appmodel.InvokeModeApply && applicationV3ChangeClass(v.class) && entry.Revision != pin {
			// The app changed while the person decided: nothing is sent,
			// and the call is asked again.
			return "stale", "revision"
		}
		invocation := appmodelcall.Build(&call, v.mode, entry, v.key)
		v.invocation, v.context = &invocation, &invocation.Context
		record.Context, record.RevisionBefore = v.context, invocation.ExpectedRevision
		if err := validateApplicationV3Command(v, command); err != nil {
			return "invalid", err.Error()
		}
		if sent, err = appmodelcall.Encode(&call, invocation); err != nil {
			return "invalid", applicationV3CodecWord(err)
		}
		return "", ""
	}
	if !v.binding {
		if outcome, reason := build(v.contextName); outcome != "" {
			return refuse(outcome, reason, v)
		}
	}
	// The application keeps one answer per idempotency key whoever sent it;
	// a key another caller sent to this instance would replay that caller's
	// answer (FAC-M34). A key the gateway generated is fresh randomness and
	// is not recorded.
	if callerKey && !s.jobs.claimKey(v.key, party) {
		return refuse("invalid", "idempotency_key", v)
	}
	// Only the gateway marks the person's call, in the tools/call _meta, and
	// only for an instance that asks for the mark (rulings 2026-11-26 person
	// call marker and 2026-11-27; FAC-M9, FAC-M14).
	byPerson := !v.binding && authorization.byPerson && slices.Contains(description.Extensions, "by_person")
	var env *appmodel.Envelope
	sentDetail := ""
	send := func() {
		raw, answered, dispatchErr := s.callMarked(ctx, &catalogue, &sent, byPerson, func(raw []byte) error {
			var err error
			env, err = applicationV3Answer(call.Tool, raw)
			if err == nil {
				err = applicationV3SecretAnswer(description, env)
			}
			return err
		}, func(ctx context.Context, b ownedApplicationBinding, _ *appmodel.GatewayCall) error {
			if b != s.bindingValue() {
				return errors.New("owned_host")
			}
			if err := authorization.recheck(ctx); err != nil {
				return err
			}
			if authorization.exactHighRisk {
				g.noteAllowedCommand(ctx, c, k, call.Tool)
			}
			return nil
		})
		_ = raw
		sentDetail = answered
		unanswered = dispatchErr != nil
		if dispatchErr != nil {
			out := "unknown"
			if applicationV3ReadingTool(call.Tool) {
				out = "unavailable"
			}
			why := "answer:unavailable"
			if errors.Is(dispatchErr, errOwnedApplicationAbandoned) {
				why = "answer:wait_ended"
			}
			if errors.Is(dispatchErr, errOwnedApplicationCatalogue) {
				why = "catalogue"
			}
			var rpc *ownedApplicationRPCError
			if errors.As(dispatchErr, &rpc) {
				why = fmt.Sprintf("answer:%d", rpc.code)
			}
			var invalid *ownedApplicationInvalidAnswer
			if errors.As(dispatchErr, &invalid) {
				why = "answer:" + applicationV3AnswerWord(invalid.cause)
				if applicationV3ReadingTool(call.Tool) {
					out = "invalid"
				}
			}
			var secret *applicationV3SecretRefusal
			if errors.As(dispatchErr, &secret) {
				out = "unknown"
				if call.Tool == "app_read" || call.Tool == "app_changes" {
					out = "invalid"
				}
				why = secret.Error()
			}
			env = applicationV3Refusal(call.Tool, out, why, v.context)
			gatewayReason = why
		}
	}
	if call.Tool == "app_describe" {
		env = &appmodel.Envelope{Description: &appmodel.DescriptionResult{Outcome: appmodel.ReadingOutcomePage, Description: g.describedFor(ctx, c, k, s, description)}}
	} else {
		send()
	}
	// A stale answer is the call's answer: the gateway never sends a call
	// again at a revision its caller did not read.
	if gatewayReason == "" {
		arguments := ""
		if !v.binding {
			arguments = string(call.Arguments)
		}
		screened = g.screenDetail(call.Application, call.Tool, description, arguments, applicationV3AnswerReason(env), sentDetail)
	}
	if env.Result != nil {
		env.Result.IdempotencyKey = ""
		if !v.binding {
			env.Result.IdempotencyKey = v.key
		}
	}
	// The caller whose command the application accepted owns the job.
	if !v.binding && gatewayReason == "" && env.Result != nil && env.Result.Outcome == appmodel.CommandOutcomeAccepted && env.Result.Job != "" {
		if !s.jobs.recordJob(env.Result.Job, party) && g.report != nil {
			g.report(fmt.Errorf("applications@3: %q answered job %.64q accepted for a second caller; its first caller keeps it", call.Application, env.Result.Job))
		}
	}
	result := applications.CallResult{Outcome: applications.OutcomeApplied, Answer: env}
	if !v.binding && keptClassCommand(k.manifest, call.Tool, v.class) && gatewayReason == "" && env.Result != nil && env.Result.Outcome == appmodel.CommandOutcomeApplied {
		// The effect reached the application even if a later receipt or
		// protected reply check fails. Activity follows the confirmed effect.
		confirmed := result
		appliedKept = &confirmed
	}
	if quietRead {
		// A permit withdrawn while the read waited releases no answer.
		if err := authorization.recheck(ctx); err != nil {
			outcome, reason := quietReadRefusal(err)
			return refuse(outcome, reason, v)
		}
	}
	result = persist(result)
	if err := authorization.recheck(ctx); err != nil {
		return applications.CallResult{Outcome: applications.OutcomeForbidden, Reason: "rights"}
	}
	return result
}

// description returns the instance's kept description and the catalogue
// count it was read at. It reads the description again once the application
// sent notifications/tools/list_changed (FAC-M17). A failure says its cause
// (applicationV3DescriptionFailure) and writes one log line.
func (g *applicationV3Gateway) description(ctx context.Context, c applicationV3Caller, k *applicationV3Kept, s *ownedApplicationSession, authorize func(context.Context) error) (*appmodel.Description, uint64, error) {
	if err := authorize(ctx); err != nil {
		return nil, 0, &applicationV3DescriptionError{outcome: "unavailable", reason: "rights"}
	}
	if err := s.guard(ctx, s.bindingValue()); err != nil {
		return nil, 0, &applicationV3DescriptionError{outcome: "unavailable", reason: "owned_host"}
	}
	s.descriptionMu.Lock()
	at := s.catalogue.Load()
	if s.description != nil && s.descriptionAt == at {
		d := s.description
		s.descriptionMu.Unlock()
		return d, at, nil
	}
	r := s.descriptionRead
	if r == nil || r.at != at {
		// The read lasts while any caller waits for it.
		readCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
		r = &applicationV3DescriptionRead{at: at, done: make(chan struct{}), cancel: cancel}
		s.descriptionRead = r
		go func() {
			defer close(r.done)
			defer cancel()
			d, err := g.readDescription(readCtx, k, s, at, authorize)
			s.descriptionMu.Lock()
			if s.descriptionRead == r {
				s.descriptionRead = nil
			}
			if err == nil {
				s.description, s.descriptionAt = d, at
				s.abandonedRoom.Store(int32(d.Bounds.CallsInFlight))
			}
			s.descriptionMu.Unlock()
			if err != nil && g.report != nil {
				outcome, reason := applicationV3DescriptionFailure(err)
				text := fmt.Sprintf("%.256s", err.Error())
				g.report(fmt.Errorf("applications@3: %q has no description (%s, %s): %s", k.manifest.Name, outcome, reason, text))
			}
			r.description, r.err = d, err
		}()
	}
	r.waiters++
	s.descriptionMu.Unlock()
	select {
	case <-r.done:
		return r.description, at, r.err
	case <-ctx.Done():
		s.descriptionMu.Lock()
		r.waiters--
		if r.waiters == 0 {
			if s.descriptionRead == r {
				s.descriptionRead = nil
			}
			r.cancel()
		}
		s.descriptionMu.Unlock()
		return nil, 0, &applicationV3DescriptionError{outcome: "unavailable", reason: "wait_ended"}
	}
}

// applicationV3DescriptionRead is one description read of an instance,
// shared by the callers waiting for it.
type applicationV3DescriptionRead struct {
	at          uint64
	done        chan struct{}
	cancel      context.CancelFunc
	waiters     int
	description *appmodel.Description
	err         error
}

// heldDescription is description for a caller that holds s.descriptionMu.
func (g *applicationV3Gateway) heldDescription(ctx context.Context, k *applicationV3Kept, s *ownedApplicationSession, authorize func(context.Context) error) (*appmodel.Description, uint64, error) {
	if err := authorize(ctx); err != nil {
		return nil, 0, &applicationV3DescriptionError{outcome: "unavailable", reason: "rights"}
	}
	if err := s.guard(ctx, s.bindingValue()); err != nil {
		return nil, 0, &applicationV3DescriptionError{outcome: "unavailable", reason: "owned_host"}
	}
	at := s.catalogue.Load()
	if s.description != nil && s.descriptionAt == at {
		return s.description, at, nil
	}
	d, err := g.readDescription(ctx, k, s, at, authorize)
	if err != nil {
		if g.report != nil {
			outcome, reason := applicationV3DescriptionFailure(err)
			g.report(fmt.Errorf("applications@3: %q has no description (%s, %s): %.256s", k.manifest.Name, outcome, reason, err.Error()))
		}
		return nil, 0, err
	}
	s.description, s.descriptionAt = d, at
	return d, at, nil
}

func (g *applicationV3Gateway) readDescription(ctx context.Context, k *applicationV3Kept, s *ownedApplicationSession, at uint64, authorize func(context.Context) error) (*appmodel.Description, error) {
	var answer *appmodel.Envelope
	call := &appmodel.GatewayCall{Application: k.manifest.Name, Instance: s.bindingValue().instance, Tool: "app_describe", Arguments: appmodel.Raw("{}")}
	_, err := s.callAt(ctx, &at, call, func(raw []byte) error {
		var err error
		answer, err = applicationV3Answer("app_describe", raw)
		return err
	}, func(ctx context.Context, _ ownedApplicationBinding, _ *appmodel.GatewayCall) error {
		return authorize(ctx)
	})
	if err != nil {
		return nil, err
	}
	if answer.Description.Outcome != appmodel.ReadingOutcomePage || answer.Description.Description == nil {
		return nil, &applicationV3DescriptionError{outcome: "unavailable", reason: "describe:" + answer.Description.Outcome.String()}
	}
	d := answer.Description.Description
	if d.Version != k.manifest.Offers.Version {
		return nil, &applicationV3DescriptionError{outcome: "unsupported", reason: "version:" + d.Version}
	}
	fitApplicationV3Description(d)
	if err := validateApplicationV3Description(d); err != nil {
		return nil, &applicationV3DescriptionError{outcome: "invalid", reason: err.Error()}
	}
	return d, nil
}

func (g *applicationV3Gateway) context(ctx context.Context, c applicationV3Caller, k *applicationV3Kept, s *ownedApplicationSession, ref appmodel.ContextRef, authorize func(context.Context) error) error {
	entries, err := g.contexts(ctx, k, s, authorize)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.Context == ref {
			return nil
		}
	}
	return errors.New("context")
}

// contexts reads the instance's contexts with their epochs and current
// revisions over the exact owned channel. The answer is read on every call:
// the revision it carries is the default expected_revision and moves with
// every change (FAC-M32).
func (g *applicationV3Gateway) contexts(ctx context.Context, k *applicationV3Kept, s *ownedApplicationSession, authorize func(context.Context) error) ([]appmodel.ContextEntry, error) {
	call := &appmodel.GatewayCall{Application: k.manifest.Name, Instance: s.bindingValue().instance, Tool: "app_contexts", Arguments: appmodel.Raw("{}")}
	var env *appmodel.Envelope
	_, err := s.call(ctx, call, func(raw []byte) error { var err error; env, err = applicationV3Answer("app_contexts", raw); return err }, func(ctx context.Context, _ ownedApplicationBinding, _ *appmodel.GatewayCall) error {
		return authorize(ctx)
	})
	if err != nil {
		return nil, err
	}
	if env.Contexts.Outcome != appmodel.ReadingOutcomePage {
		return nil, errors.New("context")
	}
	for _, entry := range env.Contexts.Contexts {
		if entry.Context.Instance != s.bindingValue().instance {
			return nil, errors.New("context")
		}
	}
	return env.Contexts.Contexts, nil
}

// pinRevision reads the current revision of the named context, or of the
// instance's current one, before the call's question. It answers "" when the
// app is not open or does not answer; an answered question then finds no
// matching revision and the call reads stale.
func (g *applicationV3Gateway) pinRevision(ctx context.Context, c applicationV3Caller, k *applicationV3Kept, instance, contextName string) string {
	s := g.session(k.manifest.Name, instance)
	if s == nil {
		return ""
	}
	entries, err := g.contexts(ctx, k, s, func(ctx context.Context) error {
		if !c.valid(g.directory.owner) {
			return errors.New("caller")
		}
		return k.recheck(ctx)
	})
	if err != nil {
		slog.Info("applications@3: the revision before the question could not be read", "application", k.manifest.Name, "error", err)
		return ""
	}
	entry, ok := appmodelcall.Context(entries, contextName)
	if !ok {
		return ""
	}
	return entry.Revision
}

// noteAllowedCommand writes the Activity line of a command the person's exact
// rule admitted, naming the target app by targetTitle.
func (g *applicationV3Gateway) noteAllowedCommand(ctx context.Context, c applicationV3Caller, k *applicationV3Kept, tool string) {
	if g.directory.activity == nil {
		return
	}
	g.directory.activity("application.command.allowed", "Used a command you allowed", map[string]string{
		"app": k.manifest.Name, "program": c.subject.Program, "command": tool, "title": g.targetTitle(ctx, k),
	})
}

// applicationV3ChangeClass reports a class whose apply changes the
// application: edit, commit, destroy, spend and send.
func applicationV3ChangeClass(class appmodel.CommandClass) bool {
	switch class {
	case appmodel.CommandClassEdit, appmodel.CommandClassCommit, appmodel.CommandClassDestroy,
		appmodel.CommandClassSpend, appmodel.CommandClassSend:
		return true
	}
	return false
}

// applicationV3SentOnce reports a change apply that carries no expected
// revision: the gateway fills the current one and sends it once.
func applicationV3SentOnce(v applicationV3Invocation, call appmodel.GatewayCall) bool {
	return !v.binding && call.ExpectedRevision == "" && v.mode == appmodel.InvokeModeApply && applicationV3ChangeClass(v.class)
}

// applicationV3RetakesStale reports a stale answer to such a call. It applied
// nothing, and its receipt is released rather than kept as the answer.
func applicationV3RetakesStale(v applicationV3Invocation, call appmodel.GatewayCall, result applications.CallResult) bool {
	return applicationV3SentOnce(v, call) && result.Outcome == applications.OutcomeApplied && result.Answer != nil &&
		result.Answer.Result != nil && result.Answer.Result.Outcome == appmodel.CommandOutcomeStale
}
