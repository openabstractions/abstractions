package main

import (
	"context"
	"errors"
	"log/slog"

	legacy "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"time"
)

// The same Program-proof listener serves both closed families. @2 keeps its
// existing generated dispatcher and its original directory operations.
func (h *applicationsHost) ApplicationContracts() []string {
	var contracts []string
	if h.v3 != nil {
		contracts = append(contracts, "abstraction.facade/applications@3", applicationsOperatorContract)
	}
	if h.messages != nil {
		contracts = append(contracts, "abstraction.facade/messages@1")
	}
	return contracts
}

func (r *applicationV3Receiver) PrepareAgentUpdate(request applications.AgentUpdateRequest) (applications.AgentUpdateResult, error) {
	return (&applicationsReceiver{host: r.host, call: r.call, ctx: r.ctx}).PrepareAgentUpdate(request)
}
func (r *applicationV3Receiver) FindAgentUpdate(request applications.AgentUpdateRequest) (applications.AgentUpdateResult, error) {
	return (&applicationsReceiver{host: r.host, call: r.call, ctx: r.ctx}).FindAgentUpdate(request)
}
func (r *applicationV3Receiver) CommitAgentUpdate(intent string) (applications.AgentUpdateResult, error) {
	return (&applicationsReceiver{host: r.host, call: r.call, ctx: r.ctx}).CommitAgentUpdate(intent)
}

func (h *applicationsHost) exchangeApplicationFrame(ctx context.Context, call *listen.FramedCall) ([]byte, error) {
	// Each decision made for this call reads the peer the listener bound
	// (rights RIGHTS-R27); a call without one decides without it.
	peer, _ := call.Peer()
	ctx = rights.WithBoundPeer(ctx, peer)
	// The call's wait ends when its caller leaves or its budget ends.
	waiting := call.WaitContext()
	if deadline, ok := ctx.Deadline(); ok {
		var end context.CancelFunc
		waiting, end = context.WithDeadline(waiting, deadline)
		defer end()
	}
	wait := context.WithValue(rights.WithBoundPeer(waiting, peer), hostLifetimeKey{}, h.ctx)
	// Applications@2, applications@3, Messages and the Panel offer methods use
	// wait and any timeout_ms the caller supplies (IPC-A1). Existing operator
	// changes finish within the call's server budget. A caller past its
	// deadline reads no reply.
	directory := &legacy.ApplicationsDispatcher{HandlerFor: func(ctx context.Context) legacy.Applications {
		return &applicationsReceiver{host: h, call: call, ctx: ctx}
	}}
	messages := &msg.MessagesDispatcher{HandlerFor: func(ctx context.Context) msg.Messages {
		return &messagesReceiver{host: h, call: call, ctx: ctx}
	}}
	if contract, _, err := legacy.ServiceMethod(call.Frame); err == nil && (contract == "abstraction.facade/endpoint@1" || contract == "abstraction.facade/endpoint@2") {
		services := []legacy.DescribedService{directory}
		if h.v3 != nil {
			services = append(services, &applications.ApplicationsDispatcher{Handler: &applicationV3Receiver{host: h, call: call, ctx: wait}},
				&applications.ApplicationsOperatorDispatcher{Handler: &applicationsOperatorReceiver{host: h, call: call, ctx: ctx}})
		}
		if h.messages != nil {
			messages.Handler = &messagesReceiver{host: h, call: call, ctx: wait}
			services = append(services, messages)
		}
		return legacy.DescribeEndpoint(call.Frame, "", "", services...)
	}
	if h.messages != nil {
		contract, _, err := legacy.ServiceMethod(call.Frame)
		if err == nil && contract == "abstraction.facade/messages@1" {
			return messages.ExchangeFrameContext(wait, call.Frame)
		}
	}
	if h.v3 != nil {
		if contract, method, err := legacy.ServiceMethod(call.Frame); err == nil && contract == applicationsOperatorContract {
			if method == "ReadModelOffer" || method == "ListModelOffers" || method == "ReserveOfferDownload" {
				dispatcher := &applications.ApplicationsOperatorDispatcher{HandlerFor: func(readCtx context.Context) applications.ApplicationsOperator {
					return &applicationsOperatorReceiver{host: h, call: call, ctx: readCtx}
				}}
				return dispatcher.ExchangeFrameContext(wait, call.Frame)
			}
			return (&applications.ApplicationsOperatorDispatcher{Handler: &applicationsOperatorReceiver{host: h, call: call, ctx: ctx}}).ExchangeFrameContext(listen.CallContext(call), call.Frame)
		}
		contract, method, err := legacy.ServiceMethod(call.Frame)
		if err == nil && contract == "abstraction.facade/applications@3" {
			r := &applicationV3Receiver{host: h, call: call, ctx: wait}
			dispatcher := &applications.ApplicationsDispatcher{HandlerFor: func(ctx context.Context) applications.Applications {
				r.ctx = ctx
				return r
			}}
			reply, dispatchErr := dispatcher.ExchangeFrameContext(wait, call.Frame)
			if method == "Call" && !r.called {
				// The strict shared header identifies this attempt; no unread key,
				// tool, arguments or caller-provided identity is recovered by hand.
				c := r.caller()
				record := appmodel.CallRecord{Subject: c.subject.Program, Outcome: "invalid", Reason: "codec", ResultDigest: "sha256:" + applicationV3BodyDigest(reply)}
				auditCtx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), time.Second)
				defer cancel()
				if h.v3.audit == nil {
					return nil, context.Canceled
				}
				if auditErr := h.v3.audit(auditCtx, record, ""); auditErr != nil {
					return nil, auditErr
				}
			}
			return reply, dispatchErr
		}
	}
	return directory.ExchangeFrameContext(wait, call.Frame)
}

type applicationV3Receiver struct {
	host   *applicationsHost
	call   *listen.FramedCall
	ctx    context.Context
	called bool
}

func (r *applicationV3Receiver) caller() applicationV3Caller {
	subject := (&applicationsReceiver{host: r.host, call: r.call, ctx: r.ctx}).caller()
	peer, _ := r.call.Peer()
	return applicationV3Caller{subject: subject, peer: peer, recheck: r.call.Recheck, matcher: r.call.MatchStartedProcess}
}

func (r *applicationV3Receiver) ConfirmReceiverStart(recipeDigest string) (legacy.ApplicationChange, error) {
	return r.host.directory.confirmMessageStart(r.ctx, r.caller(), recipeDigest), nil
}

func (r *applicationV3Receiver) SetActivation(request applications.ActivationConfiguration) (legacy.ApplicationChange, error) {
	return r.host.directory.setActivation(r.ctx, r.caller().subject, request, r.call.Recheck), nil
}

func (r *applicationV3Receiver) ReconcileActivation(expected legacy.ApplicationDescriptor) (legacy.ApplicationChange, error) {
	return r.host.directory.reconcileActivation(r.ctx, r.caller().subject, expected, r.call.Recheck), nil
}

func (r *applicationV3Receiver) Register(request applications.RegisterRequest) (applications.Change, error) {
	return r.host.v3.register(r.ctx, r.caller(), request), nil
}

// ReadAgentEnrollment is deprecated: an app's enrollment is its
// registration plus Connect, and a helper reads its app through ObserveOwn.
// It stays for older clients.
func (r *applicationV3Receiver) ReadAgentEnrollment(application string) (applications.AgentEnrollmentResult, error) {
	return (&applicationsReceiver{host: r.host, call: r.call, ctx: r.ctx}).ReadAgentEnrollment(application)
}
func (r *applicationV3Receiver) RequestSetup(use string) (applications.SetupResult, error) {
	return r.host.setup.request(r.ctx, r.host.directory, r.caller().subject, use), nil
}
func (r *applicationV3Receiver) ReceiveSetupRequest(after string) (applications.SetupRequestRead, error) {
	if r.call == nil {
		return applications.SetupRequestRead{Outcome: applications.OutcomeForbidden}, nil
	}
	return r.host.setup.read(r.ctx, r.host.directory, r.caller().subject, after, r.call.Recheck), nil
}
func (r *applicationV3Receiver) ReportSetupStep(receipt applications.SetupPresenterReceipt) (applications.SetupStepReport, error) {
	if r.call == nil {
		return applications.SetupStepReport{Outcome: applications.OutcomeForbidden}, nil
	}
	return r.host.setup.report(r.ctx, r.host.directory, r.caller().subject, receipt, r.call.Recheck), nil
}
func (r *applicationV3Receiver) ReadSignInStart() (applications.SignInStartResult, error) {
	return r.host.directory.readSignInStart(r.ctx, r.caller().subject, &r.host.signIn), nil
}

// SetAgentEnrollment is deprecated: an app's enrollment is its registration
// plus Connect. It stays for older clients.
func (r *applicationV3Receiver) SetAgentEnrollment(request applications.AgentEnrollmentRequest) (applications.AgentEnrollmentResult, error) {
	return (&applicationsReceiver{host: r.host, call: r.call, ctx: r.ctx}).SetAgentEnrollment(request)
}
func (r *applicationV3Receiver) AskConfirmation(application string) (legacy.ApplicationChange, error) {
	return r.host.directory.askConfirmation(r.ctx, r.caller().subject, application), nil
}
func (r *applicationV3Receiver) Remove(request applications.ChangeRequest) (applications.Change, error) {
	return r.host.v3.change(r.ctx, r.caller(), request.Application, request.ExpectedRevision, "remove"), nil
}
func (r *applicationV3Receiver) Announce(key string, presence legacy.ApplicationPresence) (legacy.ApplicationChange, error) {
	defer r.host.reportSlowPresence("announce", time.Now())
	c := r.caller()
	change := r.host.v3.announce(r.ctx, c, key, presence)
	if change.Outcome != legacy.ApplicationOutcomeApplied {
		logPresenceRefusal("announce", presence.Application, c.peer, change.Outcome.String(), change.Reason, change.Reason, nil)
	}
	return change, nil
}
func (r *applicationV3Receiver) Withdraw(application, instance string) (legacy.ApplicationChange, error) {
	c := r.caller()
	session, ok := applicationSession(c.peer)
	if !ok || !c.valid(r.host.owner) {
		return appChange(legacy.ApplicationOutcomeForbidden, ""), nil
	}
	return r.host.directory.withdrawInSession(r.ctx, c.subject, session, application, instance), nil
}
func (r *applicationV3Receiver) Observe(query applications.Query) (applications.Page, error) {
	return r.host.v3.observe(r.ctx, r.caller(), query), nil
}
func (r *applicationV3Receiver) ObserveOwn(cursor string, waitMs int64) (applications.OwnRegistrationPage, error) {
	return r.host.v3.observeOwn(r.ctx, r.caller(), cursor, waitMs), nil
}
func (r *applicationV3Receiver) Activate(key string, request applications.ActivateRequest) (applications.ActivationResult, error) {
	return r.host.v3.activate(r.ctx, r.caller(), key, request), nil
}
func (r *applicationV3Receiver) Describe(query appmodel.ApplicationsQuery) (applications.DescribeResult, error) {
	return r.host.v3.describe(r.ctx, r.caller(), query), nil
}
func (r *applicationV3Receiver) Open(key string, request applications.OpenRequest) (applications.OpenResult, error) {
	return r.host.v3.open(r.ctx, r.caller(), key, request), nil
}
func (r *applicationV3Receiver) DescribeOpen(query appmodel.OpenHandleQuery) (applications.DescribeResult, error) {
	return r.host.v3.describeOpen(r.caller(), query), nil
}
func (r *applicationV3Receiver) Commands(query appmodel.CommandsQuery) (applications.CommandsResult, error) {
	return r.host.v3.commands(r.ctx, r.caller(), query), nil
}
func (r *applicationV3Receiver) Call(key string, call appmodel.GatewayCall) (applications.CallResult, error) {
	r.called = true
	return r.host.v3.call(r.ctx, r.caller(), key, call, nil), nil
}

// CallWithDetail is Call with the application's sentence beside an app:
// reason (architect ruling 2026-11-27). Receipt, key, admission and replay
// are Call's.
func (r *applicationV3Receiver) CallWithDetail(key string, call appmodel.GatewayCall) (applications.CallWithDetailResult, error) {
	r.called = true
	var detail string
	result := r.host.v3.call(r.ctx, r.caller(), key, call, &detail)
	return applications.CallWithDetailResult{Outcome: result.Outcome, Answer: result.Answer, Reason: result.Reason, Detail: detail}, nil
}

// applicationsOperatorContract is the operator-only applications service
// (architect ruling 2026-11-11): the Panel's ExpectConnect. Applications and
// the MCP gateway reach applications@3, which does not carry it.
const applicationsOperatorContract = "abstraction.applications/operator@1"

// applicationsOperatorReceiver serves abstraction.applications/operator@1.
// Admission is the listener's same-account Program proof of the caller and
// the runtime's operator check narrowed to the Panel program
// (expectConnect).
type applicationsOperatorReceiver struct {
	host *applicationsHost
	call *listen.FramedCall
	ctx  context.Context
}

// ExpectConnect is deprecated: it records the person's Connect click for an
// app's registration and binds no image. It stays for older clients.
func (r *applicationsOperatorReceiver) ExpectConnect(expectation applications.ConnectExpectation) (legacy.ApplicationChange, error) {
	refused := legacy.ApplicationChange{Outcome: legacy.ApplicationOutcomeForbidden, Reason: "caller"}
	if r.call == nil {
		return refused, nil
	}
	subject := (&applicationsReceiver{host: r.host, call: r.call, ctx: r.ctx}).caller()
	directory := r.host.directory
	peer, err := r.call.Peer()
	if subject.Program == "" || identity.ValidOneBoxSubject(subject.Program) || err != nil || directory.connectPeer == nil ||
		!directory.connectPeer(r.ctx, peer) || r.call.Recheck() != nil {
		return refused, nil
	}
	return directory.expectConnect(r.ctx, subject, expectation), nil
}

// RemoveForPerson is the person's Remove from Apps. It admits the bound Panel
// alone, as Connect does.
func (r *applicationsOperatorReceiver) RemoveForPerson(request applications.ChangeRequest) (applications.Change, error) {
	forbidden := applications.Change{Outcome: applications.OutcomeForbidden, Reason: "caller"}
	if r.call == nil {
		return forbidden, nil
	}
	d := r.host.directory
	c := (&applicationsReceiver{host: r.host, call: r.call, ctx: r.ctx}).caller()
	peer, err := r.call.Peer()
	if c.Program == "" || identity.ValidBoxSubject(c.Program) || err != nil || d.connectPeer == nil {
		return forbidden, nil
	}
	return r.host.turnOff(r.ctx, c, request, func() error {
		if !d.connectPeer(r.ctx, peer) {
			return errors.New("applications: RemoveForPerson requires the Panel")
		}
		return r.call.Recheck()
	}), nil
}

// turnOff is the Apps page's Turn off. The removal record and the dropped
// registration are its answer; the app's entry in its own settings is
// taken out after it.
func (h *applicationsHost) turnOff(ctx context.Context, who rwire.Subject, request applications.ChangeRequest, authorize func() error) applications.Change {
	// The title is read before the registration that holds it is dropped.
	title := h.directory.applicationTitle(request.Application)
	change := h.directory.removeForPerson(ctx, who, request, authorize)
	if change.Outcome == applications.OutcomeApplied {
		h.removeEntryAfterTurnOff(ctx, request.Application, title)
	}
	return change
}

// RemovalsForPerson lists the person's removals. It admits the bound Panel
// alone, as Connect does.
func (r *applicationsOperatorReceiver) RemovalsForPerson(cursor string) (applications.RemovalPage, error) {
	forbidden := applications.RemovalPage{Outcome: applications.OutcomeForbidden, Removals: []applications.Removal{}, Reason: "caller"}
	if r.call == nil {
		return forbidden, nil
	}
	d := r.host.directory
	c := (&applicationsReceiver{host: r.host, call: r.call, ctx: r.ctx}).caller()
	peer, err := r.call.Peer()
	if c.Program == "" || identity.ValidBoxSubject(c.Program) || err != nil || d.connectPeer == nil {
		return forbidden, nil
	}
	return d.removalsForPerson(r.ctx, c, cursor, func() error {
		if !d.connectPeer(r.ctx, peer) {
			return errors.New("applications: RemovalsForPerson requires the Panel")
		}
		return r.call.Recheck()
	}), nil
}

// ObserveConnections is the Apps page's one read: every app of this
// account with its state, for the bound Panel alone.
func (r *applicationsOperatorReceiver) ObserveConnections(cursor string, waitMs int64) (applications.ApplicationConnectionPage, error) {
	forbidden := applications.ApplicationConnectionPage{Outcome: applications.OutcomeForbidden, Applications: []applications.ApplicationConnection{}, Reason: "caller"}
	if r.call == nil {
		return forbidden, nil
	}
	d := r.host.directory
	c := (&applicationsReceiver{host: r.host, call: r.call, ctx: r.ctx}).caller()
	peer, err := r.call.Peer()
	if c.Program == "" || identity.ValidBoxSubject(c.Program) || err != nil || d.connectPeer == nil {
		return forbidden, nil
	}
	return d.observeConnections(r.ctx, c, cursor, waitMs, func() error {
		if !d.connectPeer(r.ctx, peer) {
			return errors.New("applications: ObserveConnections requires the Panel")
		}
		return r.call.Recheck()
	}), nil
}

// removeForPerson is RemoveForPerson after the caller's Program proof;
// authorize proves the bound Panel.
func (d *applicationDirectory) removeForPerson(ctx context.Context, who rwire.Subject, request applications.ChangeRequest, authorize func() error) applications.Change {
	if who.Account != d.owner || authorize == nil || authorize() != nil {
		return applications.Change{Outcome: applications.OutcomeForbidden, Reason: "caller"}
	}
	if change, held := d.removeHeldForPerson(ctx, request); held {
		return change
	}
	return applicationV3NativeChange(d.changeApplicationV3(ctx, who, request.Application, request.ExpectedRevision, "remove_person"))
}

func (r *applicationsOperatorReceiver) Connect(request applications.ChangeRequest) (applications.ConnectResult, error) {
	forbidden := applications.ConnectResult{Outcome: applications.ConnectOutcomeForbidden, Reason: "caller"}
	if r.call == nil {
		return forbidden, nil
	}
	d := r.host.directory
	subject := (&applicationsReceiver{host: r.host, call: r.call, ctx: r.ctx}).caller()
	peer, err := r.call.Peer()
	if subject.Program == "" || identity.ValidBoxSubject(subject.Program) || err != nil || d.connectPeer == nil {
		return forbidden, nil
	}
	authorize := func() error {
		if !d.connectPeer(r.ctx, peer) {
			return errors.New("applications: Connect requires the Panel")
		}
		return r.call.Recheck()
	}
	if authorize() != nil {
		return forbidden, nil
	}
	if r.host.v3 == nil {
		return applications.ConnectResult{Outcome: applications.ConnectOutcomeUnavailable, Reason: "registration"}, nil
	}
	return r.host.turnOn(r.ctx, subject, request, authorize), nil
}

// enrollmentConnectResult is Turn on's answer when the agent enrollment
// it ran did not apply: the enrollment's outcome as a Connect outcome, with
// its reason.
func enrollmentConnectResult(enrolled applications.AgentEnrollmentResult, revision string) applications.ConnectResult {
	outcome := applications.ConnectOutcomeUnavailable
	switch enrolled.Outcome {
	case applications.OutcomeConflict, applications.OutcomeStale:
		outcome = applications.ConnectOutcomeConflict
	case applications.OutcomeInvalid:
		outcome = applications.ConnectOutcomeInvalid
	case applications.OutcomeForbidden:
		outcome = applications.ConnectOutcomeForbidden
	}
	return applications.ConnectResult{Outcome: outcome, Reason: enrolled.Reason, Revision: revision}
}

// afterPress is the context of work a press starts after its answer: it
// ends with the runtime and has no time limit, as the person's press and the
// saving of its answer have none. Waits inside the work take their limits
// from the app's manifest. It carries none of the call's values, as the call
// has ended when it runs.
func (h *applicationsHost) afterPress(ctx context.Context) (context.Context, context.CancelFunc) {
	after := h.ctx
	if lifetime, ok := ctx.Value(hostLifetimeKey{}).(context.Context); ok {
		after = lifetime
	}
	if after == nil {
		// A host built without a lifetime ends the work when the program does.
		after = context.WithoutCancel(ctx)
	}
	return context.WithCancel(after)
}

// carryOutAllow is Turn on for the person's Allow on name's connect
// question, as subject. The app must still be registered with no removal
// record: a Remove after the Allow stays, and only the person's own Connect
// takes it back. An answer is carried out once: a later registration or
// question that joins it finds it applied and changes nothing.
func (h *applicationsHost) carryOutAllow(ctx context.Context, subject rwire.Subject, name, revision string, authorize func() error) applications.ConnectResult {
	if !h.directory.answerStands(ctx, name) {
		return applications.ConnectResult{Outcome: applications.ConnectOutcomeConflict, Revision: revision, Reason: "removed"}
	}
	if answer, ok := ctx.Value(connectAnswerKey{}).(connectAnswer); ok && h.v3 != nil && h.v3.policy != nil {
		if applied, err := h.v3.policy.policy.AppliedFirstUseAllowContext(ctx, answer.id); err == nil && applied {
			return applications.ConnectResult{Outcome: applications.ConnectOutcomeConflict, Revision: revision, Reason: "answered"}
		}
	}
	return h.turnOn(ctx, subject, applications.ChangeRequest{Application: name, ExpectedRevision: revision}, authorize)
}

// turnOn is the Apps page's Turn on. It completes the app's name, requests
// and enrollment, and writes the app's own settings in the same call. An
// installed integration the person turned off registers again from its
// installed image first, so Turn on gives the app back in one press.
func (h *applicationsHost) turnOn(ctx context.Context, subject rwire.Subject, request applications.ChangeRequest, authorize func() error) applications.ConnectResult {
	d := h.directory
	// An enrollment the person would be asked about, as the Panel's switch
	// pressed right after the person's Allow, waits until this press ends
	// and then reads the enrollment the press wrote.
	defer d.turningOn.begin(request.Application)()
	if held := d.pending.byRevision(request.Application, request.ExpectedRevision); held != nil {
		// The row of a registration that waits for the person's answer:
		// the press applies it, with the press as the name's answer, and
		// turns the registered app on.
		revision, refused := h.connectHeld(ctx, held, authorize)
		if refused != nil {
			return *refused
		}
		request.ExpectedRevision = revision
	}
	// The decision about the app's held enrollment place is read before
	// the press's Connect moves any pin.
	place := d.turnOnPlaceDecision(ctx, request.Application)
	// The press is the person's Connect: a Block an earlier Remove wrote on
	// the app's program goes before the app registers again.
	if program := d.registeredPrograms(ctx)[request.Application]; program != "" && h.v3.policy != nil && authorize != nil && authorize() == nil {
		if err := h.v3.policy.dropRemovedBlock(program); err != nil {
			slog.Warn("applications: the earlier Remove's Block stays", "app", request.Application, "error", err)
		}
	}
	result := h.v3.connectManifest(ctx, subject, request, authorize)
	settled := result.Outcome == applications.ConnectOutcomeApplied || result.Outcome == applications.ConnectOutcomeUnchanged
	if settled && !d.registeredName(request.Application) {
		if found, ok := d.installedIntegrationFound(request.Application); ok {
			d.registerIntegration(ctx, d.registeredPrograms(ctx), found)
			place = d.turnOnPlaceDecision(ctx, request.Application)
			if revision, ok := d.registeredRevisions(ctx)[request.Application]; ok {
				result = h.v3.connectManifest(ctx, subject, applications.ChangeRequest{Application: request.Application, ExpectedRevision: revision}, authorize)
			}
		}
	}
	if result.Outcome == applications.ConnectOutcomeApplied || result.Outcome == applications.ConnectOutcomeUnchanged {
		d.forgetNotNowOfApp(ctx, request.Application)
		// The press answers the app's open connect question.
		if program := d.registeredPrograms(ctx)[request.Application]; program != "" && h.v3.asks != nil {
			h.v3.asks.answerConnectByPress(program, request.Application, authorize)
		}
	}
	if (result.Outcome == applications.ConnectOutcomeApplied || result.Outcome == applications.ConnectOutcomeUnchanged) && d.registeredName(request.Application) {
		// An app that declares an agent section gets its agent enrollment
		// in the same press.
		if d.declaresAgentSection(ctx, request.Application) {
			current := d.currentAgentEnrollment(ctx, request.Application)
			revision := ""
			if current.Enrollment != nil {
				revision = current.Enrollment.Revision
			}
			enrolled := d.enrollByTurnOn(ctx, subject, request.Application, revision, place, authorize)
			if enrolled.Outcome == applications.OutcomeConflict && enrolled.Reason == "revision" {
				// An enrollment that began before this press wrote its
				// pending mark after the read above: the press reads the
				// enrollment again and enrolls at its revision, and the
				// question that mark waited for closes. Any other change,
				// as a turn-off, stands.
				if again := d.currentAgentEnrollment(ctx, request.Application); again.Enrollment != nil && again.Enrollment.Revision != revision &&
					again.Enrollment.State == applications.AgentEnrollmentStatePending {
					revision = again.Enrollment.Revision
					enrolled = d.enrollByTurnOn(ctx, subject, request.Application, revision, place, authorize)
				}
			}

			if enrolled.Outcome != applications.OutcomeApplied {
				slog.Warn("applications: Turn on could not enroll the app's agent", "app", request.Application, "outcome", enrolled.Outcome.String(), "reason", enrolled.Reason)
				return enrollmentConnectResult(enrolled, result.Revision)
			} else {
				if enrolled.Enrollment != nil && enrolled.Enrollment.Revision != revision {
					// The press moved the enrollment, so it changed something
					// even where every permit and the pin already fit.
					result.Outcome, result.Reason = applications.ConnectOutcomeApplied, ""
				}
				d.endEarlierImagePresences(ctx, request.Application)
			}
		}
		// The press is the answer. The Panel gets it at once, the row reads
		// Connecting, and the app's own settings are written after it.
		name := request.Application
		// The runtime's Close waits for the settings write as for every
		// worker. A runtime already stopping starts it no more, and the
		// next start's check connects the app.
		if !h.reserveWorker() {
			return result
		}
		d.connections.update(name, func(r *appConnection) { r.InProgress, r.Failure = true, "" })
		after, cancel := h.afterPress(ctx)
		go func() {
			defer h.workers.Done()
			defer cancel()
			if h.connectApp(after, subject.Account, name, applications.ConnectedByTurnOn) == nil {
				h.writeConnectionActivity(name, applications.ConnectedByTurnOn)
			}
		}()
	}
	return result
}
