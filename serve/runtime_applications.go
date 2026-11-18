package main

import (
	"context"
	"errors"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstraction-facade/go/grants"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"log"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
)

// runtimeApplicationsEndpoint is the one name of the applications listener.
func runtimeApplicationsEndpoint(options runtimeFlags) (string, error) {
	return options.companionEndpoint("applications-v1", "", "applications")
}

func composeApplications(ctx context.Context, options runtimeFlags, policy *runtimeRights, report func(error)) (*applicationsHost, string, error) {
	if policy == nil {
		return nil, "", errors.New("applications: rights policy unavailable")
	}
	state, err := credentialsState(options)
	if err != nil {
		return nil, "", err
	}
	endpoint, err := runtimeApplicationsEndpoint(options)
	if err != nil {
		return nil, "", err
	}
	signerRevocationChecks.keepIn(filepath.Join(state, "revoked-signers"))
	directory, err := openApplications(ctx, state, policy.owner, func(ctx context.Context, s rwire.Subject, action, resource string) (bool, error) {
		decision := policy.decide(ctx, s, action, resource)
		if decision.Outcome == rwire.DecisionOutcomeUnavailable {
			return false, errors.New("applications: policy unavailable")
		}
		return decision.Outcome == rwire.DecisionOutcomePermitted, nil
	}, options.applications...)
	if err != nil {
		return nil, "", err
	}
	directory.repairRegistrationEnrollments(ctx)
	// Only the operator programs read the start log (APPLICATIONS.md).
	directory.operator = policy.isOperator
	// Only the Panel records a person's Connect click (ExpectConnect).
	directory.connectPanel = policy.isPanel
	directory.connectPeer = policy.isPanelPeer
	directory.imageStanding = policy.imageStanding
	directory.connectReport = report
	directory.programConfigKeep = policy.keepProviderConfig
	directory.programConfigRemove = policy.removeProviderConfig
	directory.programConfigReconcile = policy.retireProviderConfigChecked
	directory.programConfigReport = report
	directory.programHoldKeep = policy.permitKeptHolds
	directory.programHoldReceipt = policy.adoptKeptHoldReceipts
	directory.programHoldGrant = policy.grantKeptHolds
	directory.programHoldRetire = policy.retireKeptHolds
	directory.setupChatGrant = policy.grantSetupChat
	directory.agentExcluded = applicationAgentGatewayExclusion
	if options.isolated != "" {
		// An isolated runtime is not the installed one, so the installed
		// lookup, which requires that, would refuse every enrollment
		// (A-JRN2). It still excludes the installed shared gateway image when
		// one is installed (decisions/JOURNEY-SCOPE.md 1). The person's Keep
		// question still decides.
		directory.agentExcluded = isolatedAgentGatewayExclusion
	}
	// Owner, 2026-10-31 ("attach to all sessions") and 2026-11-09 (dormant
	// chats must be reachable): a question wakes the receiver's own existing
	// chat through its integration's wake. Starts stay limited to retained
	// chats; a question never starts a new session. Registration and the
	// standing message permission grant no start: the person's per-direction
	// start permit, the Agent starts settings and the hourly limit decide.
	directory.messageStartForm = messageStartRecipeForm(directory.nativeStartSession)
	directory.messageStartChatsOnly = true
	if err := policy.configureMessagePermits(directory); err != nil {
		return nil, "", err
	}
	directory.registeredSelf = policy.permitOperatorsOnRegistration(ctx, report)
	directory.receiveGrant = policy.receiveGrant
	directory.receiveReleased = policy.releaseReceiveName
	policy.fullToolsSenderRegistered = directory.registeredName
	policy.fullToolsProgramRegistered = func(ctx context.Context, program string) (bool, error) {
		name, err := directory.applicationNameForProgram(ctx, program, false)
		return name != "", err
	}
	// A lost removals record is made good once every registration is read:
	// before that, a registered app would look unregistered.
	sweepLost := func(ctx context.Context) {
		if policy.fullTools.recordLost() {
			policy.sweepUnregisteredFullTools(ctx)
		}
	}
	var attached atomic.Bool
	directory.v3Attached = func(ctx context.Context) {
		attached.Store(true)
		sweepLost(ctx)
		// The recorded Allows that waited for the registrations complete now.
		if wake := policy.allowsWake; wake != nil {
			wake()
		}
	}
	policy.allowsReady = attached.Load
	// A sweep that could not read a registration finishes on the next
	// registration change once every registration is read.
	directory.allowsRemoved = func(name, program string) error {
		if release := policy.allowsRemoved; release != nil {
			return release(name, program)
		}
		return nil
	}
	directory.registrationsChanged = func(ctx context.Context) {
		// A recorded Allow waiting for a registration completes now.
		if wake := policy.allowsWake; wake != nil {
			wake()
		}
		if attached.Load() {
			sweepLost(ctx)
		}
	}
	var unattachedLogged sync.Once
	policy.fullToolsSweep = func(ctx context.Context) {
		if !attached.Load() {
			unattachedLogged.Do(func() {
				slog.Warn("applications: the registrations were not read; full-tools requests stay unavailable until OpenAbstractions starts again")
			})
			return
		}
		sweepLost(ctx)
	}
	directory.receiveAwait = policy.awaitReceiveName
	directory.receiveGrantAsked = policy.receiveGrantAsked
	directory.takeOverName = policy.takeOverName
	directory.grantUnheldName = policy.grantUnheldName
	policy.startCarries = func(ctx context.Context, name string) ([]rights.RuleCarry, error) {
		return directory.startCarries(ctx, policy, name)
	}
	directory.nameHeldBy = policy.nameHeldBy
	directory.nameRefused = policy.nameRefused
	directory.nameHolder = policy.nameHolder
	directory.heldPanelRegistered = policy.heldPanelRegistered(report)
	directory.activity = policy.writeActivity
	policy.turnedOff = directory.turnedOffProgram
	directory.agentHostCarried = policy.agentHostCarried
	directory.carryPackagePermits = policy.carryProgramPermits
	directory.legacyProgramForgotten = policy.forgetLegacyProgram
	listener, err := openApplicationsListener(endpoint, directory, policy.owner, report)
	if err == nil {
		listener.registrationRights = policy
		directory.pendingLife = listener.ctx
		signerRevocationChecks.runUnder(listener.ctx)
		listener.stopProviderConfig = directory.followProviderConfig(listener.ctx)
	}
	// Engine check's own runtime serves no messaging: no message store, no
	// discovery of the person's agent sessions and no message starts
	// (architect ruling 48a.1).
	if err == nil && !options.engineCheck {
		directory.launchMessageStart = newOwnedMessageStartLauncher(directory, listener.ctx)
		listener.messages, err = openMessageStore(state, directory.now)
		listener.messageRights = policy
		if err != nil {
			listener.Close()
			return nil, "", err
		}
		listener.messages.loopLimit = listener.messages.configuredMessageLoopLimit
		listener.messages.chatRetired = policy.forgetFullToolsChat
		directory.chatCarry = listener.messages.carryChats
		directory.chatKeepCarry = listener.messages.carryChatsByKeep
		directory.chatKeepNote = listener.messages.noteLauncherKeep
		listener.messages.registeredBox = directory.registersOwnBox
		wireActionApprovals(policy, listener, directory)
		followBoxRemovals(listener.ctx, listener.messages)
		composeMessageDiscovery(listener.ctx, directory, listener.messages, func(ctx context.Context, application string) bool {
			settings, err := listener.readMessageStartSettings(ctx, application)
			return err == nil && settings.Receiver
		})
		directory.integrationChats = func(ctx context.Context, account, desktop, name, cursor string) (*msg.ChatsResult, error) {
			lister, ok := listener.integrationInstances().(integrationChatLister)
			if !ok {
				return nil, errIntegrationChatsUnknown
			}
			return lister.chats(ctx, account, desktop, name, cursor)
		}
	}
	return listener, endpoint, err
}

// registeredPanelWhy is the reason of the Panel's read and activate rows for
// an app it registered; the read row also covers the app's own page.
const registeredPanelWhy = "added when this app was first registered; lets the Panel show the app and its page"

// registeredPanelWhyBefore is the reason the same rows carry in records
// written by earlier versions.
const registeredPanelWhyBefore = "added when this app was first registered"

// addPanelRegistrationPermissions runs after the directory releases its lock.
// The same framed call proves the Panel before the edit and rechecks its
// captured peer in the edit. Only the outer checks open program paths.
func (r *applicationsReceiver) addPanelRegistrationPermissions(caller rwire.Subject, name string) {
	policy, ctx, call := r.host.registrationRights, r.ctx, r.call
	peer, err := call.Peer()
	if err != nil || !r.panelRegistrar(caller, peer) {
		return
	}
	authorize := panelRegistrationAuthorization(ctx, call.Peer, peer)
	if authorize() != nil {
		return
	}
	policy.addPanelRegistrationRules(ctx, caller, name, authorize, r.host.report)
}

// panelRegistrar reports whether peer is this call's verified caller and the
// person's Panel, an operator outside every box.
func (r *applicationsReceiver) panelRegistrar(caller rwire.Subject, peer *identity.Peer) bool {
	policy := r.host.registrationRights
	if policy == nil || peer == nil || r.verifiedCaller(peer) != caller || caller.Program == "" {
		return false
	}
	return policy.authorizeOperator(r.ctx, peer) == nil && policy.isPanelPeer(r.ctx, peer) && policy.isPanel(caller.Program)
}

// addPanelRegistrationRules records the Panel's read and activate rows for
// the entry name it registered.
func (r *runtimeRights) addPanelRegistrationRules(ctx context.Context, caller rwire.Subject, name string, authorize func() error, report func(error)) {
	resource := "app:" + name
	rules := r.permissionRules(caller.Program, []installationRule{
		{ActionApplicationRead, resource},
		{ActionApplicationActivate, resource},
	})
	edit := rights.RuleEdit{By: r.self(), Why: registeredPanelWhy, Exact: true}
	if _, err := r.ensureAutomaticPermissionState(ctx, rules, edit, authorize); err != nil && report != nil {
		report(errors.New("applications: initial Panel permissions could not be recorded"))
	}
}

// heldPanelRegistered is addPanelRegistrationPermissions for an entry a held
// Panel registration created after the person's Allow. The registering call
// has ended, so the caller's standing is read again: its program must still
// be an admitted Panel image and an operator of this account.
func (r *runtimeRights) heldPanelRegistered(report func(error)) func(context.Context, rwire.Subject, string) {
	return func(ctx context.Context, caller rwire.Subject, name string) {
		standing := func() error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if caller.Account != r.owner || !r.isPanel(caller.Program) || !r.isOperator(caller.Program) {
				return errors.New("applications: the registering Panel no longer stands")
			}
			return nil
		}
		if standing() != nil {
			return
		}
		r.addPanelRegistrationRules(ctx, caller, name, ctx.Err, report)
	}
}

// panelRegistrationAuthorization retains the one call's Peer method. The
// edit invokes it under the Rights lock, without matching an image or
// resolving a subject there.
func panelRegistrationAuthorization(ctx context.Context, callPeer func() (*identity.Peer, error), peer *identity.Peer) func() error {
	return func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		current, err := callPeer()
		if err != nil {
			return err
		}
		if current != peer {
			return errors.New("applications: Panel call changed")
		}
		return ctx.Err()
	}
}

// composeMessageDiscovery makes the registered launchers' read-only listing
// the production discovery of existing conversations (architect ruling 1,
// AB-1s), named by the store's one chat-* name function.
func composeMessageDiscovery(lifetime context.Context, directory *applicationDirectory, store *messageStore, enabled func(context.Context, string) bool) {
	name := func(program, chat string) string { return store.chatContextName(directory.owner, program, chat) }
	discovery := newMessageDiscovery(lifetime, directory.fetchAgentSessions(name, enabled), directory.now)
	directory.messageAttachSessions = func(ctx context.Context, application string) ([]applicationAttachSession, error) {
		return discovery.sessions(ctx, application, false), nil
	}
	directory.messageAttachRefresh = func(ctx context.Context, application string) []applicationAttachSession {
		return discovery.sessions(ctx, application, true)
	}
	directory.messageAttachWarm = discovery.warm
	directory.messageChatsChanged = discovery.changed
	directory.messageAttachCurrent = discovery.current
}
func configureApplications(o *host.Options, h *applicationsHost, endpoint string) {
	if h == nil {
		return
	}
	o.Applications = h
	o.ApplicationsEndpoint = endpoint
	o.RightsActions = append(o.RightsActions, ActionApplicationManage, ActionApplicationRead, ActionApplicationAnnounce, ActionApplicationActivate, ActionApplicationRegisterSelf)
	if h.messages != nil {
		// The full-tools rule is the receiving agent's own, read by its MCP
		// connection for a turn another agent's message started (S5 ruling).
		o.RightsActions = append(o.RightsActions, ActionApplicationMessage, grants.ApplicationMessageStartAction, grants.ApplicationMessageFullToolsAction, grants.ApplicationReceiveAction)
	}
	if h.v3 != nil {
		o.RightsActions = append(o.RightsActions, appmodel.CommandActions...)
	}
}

// heldApplications stands in for an applications host whose store another
// program held at the start: the runtime publishes its contracts not ready,
// so a client hears not ready and tries again until the runtime starts again.
type heldApplications struct{}

func (heldApplications) Serve(ctx context.Context) error { <-ctx.Done(); return nil }
func (heldApplications) Close() error                    { return nil }
func (heldApplications) ApplicationsReady() bool         { return false }
func (heldApplications) ApplicationContracts() []string {
	return []string{applicationsV3Contract, applicationsOperatorContract, "abstraction.facade/messages@1"}
}

// Isolated runtimes never change installed login integration. The installed
// runtime observes its own Applications service, including the initial state;
// it does not derive a count from Panel, provider declarations or live presence.
func startApplicationsLogon(ctx context.Context, options runtimeFlags, h *applicationsHost, apply runtimeLogonApply, report func(error)) func() {
	if options.isolated != "" || h == nil {
		return func() {}
	}
	h.signIn.bind(readRuntimeLogon)
	return watchRuntimeLogon(ctx, h.directory.loginState, apply, report)
}

// registeredSelfWhy is the reason on the operator rules a self-registration
// writes.
const registeredSelfWhy = "registered by the app"

// permitOperatorsOnRegistration has a self-registration listed and started
// by the operator programs (APPLICATIONS.md): it writes read and activate on
// the entry for each operator with no rule there, a Block included, and
// reports a failure without undoing the registration. The registering
// program receives no rule.
func (r *runtimeRights) permitOperatorsOnRegistration(ctx context.Context, report func(error)) func(name string) {
	return func(name string) {
		resource := "app:" + name
		rules := []installationRule{{ActionApplicationRead, resource}, {ActionApplicationActivate, resource}}
		if err := r.permitOperators(ctx, rules, registeredSelfWhy); err != nil && report != nil {
			report(err)
		}
	}
}

// registeredApplicationWhy is the reason on the operator rules that list and
// start a registered application.
const registeredApplicationWhy = "listed by the operator programs"

// registeredApplicationRule reports whether an operator program gets the rule
// when an application registers.
func registeredApplicationRule(action, resource string) bool {
	return strings.HasPrefix(resource, "app:") && (action == ActionApplicationRead || action == ActionApplicationActivate)
}

// permitRegisteredApplications restores each operator program's read and
// activate rules for names. Rules already present, and rules the person
// removed, stay as they are.
func (r *runtimeRights) permitRegisteredApplications(ctx context.Context, names []string) error {
	if len(names) == 0 {
		return nil
	}
	rules := make([]installationRule, 0, 2*len(names))
	for _, name := range names {
		resource := "app:" + name
		rules = append(rules, installationRule{ActionApplicationRead, resource}, installationRule{ActionApplicationActivate, resource})
	}
	return r.permitOperators(ctx, rules, registeredApplicationWhy)
}

// installedAgentGatewayKey finds the installed shared gateway image; tests
// replace it.
var installedAgentGatewayKey = installedSharedGatewayKey

// isolatedAgentGatewayExclusion excludes the installed shared gateway image
// when one is installed and nothing when none is.
func isolatedAgentGatewayExclusion(ctx context.Context, _ string, key string) (bool, error) {
	installed, found, err := installedAgentGatewayKey(ctx)
	if err != nil || !found {
		return false, err
	}
	return key == installed, ctx.Err()
}

// wireActionApprovals gives the rights the message threads, the watch
// advance and the wake counter action approvals use.
func wireActionApprovals(policy *runtimeRights, listener *applicationsHost, directory *applicationDirectory) {
	policy.messageThreads = listener.messages.threads
	policy.approvalAsked = listener.messages.advance
	policy.serviceEvent = func(ctx context.Context, account, application, contextName, from string, e msg.ServiceEvent) {
		actor, ok := directory.messageAccessNoticeActor(ctx, account, application, contextName)
		if !ok {
			return
		}
		if err := listener.messages.publishServiceEvent(ctx, actor, from, e); err != nil {
			log.Printf("messages: service record %s %s for %s chat %s not written: %v", e.Service, e.State, application, contextName, err)
		}
	}
	policy.approvalWake = func(ctx context.Context, application, askingProgram string, wake approvalWakeRow) bool {
		settings, err := listener.readMessageStartSettings(ctx, application)
		if err != nil {
			log.Printf("asks: approval wake %s not offered: start settings unavailable: %v", wake.ID, err)
			return false
		}
		repeats, err := listener.messages.configuredMessageLoopLimit(ctx, messageLoopPairKey(wake.Program, askingProgram))
		if err != nil {
			log.Printf("asks: approval wake %s not offered: reply limit unavailable: %v", wake.ID, err)
			return false
		}
		return reserveApprovalWake(ctx, filepath.Join(directory.dir, applicationApprovalWakesFile), wake, settings.PerHour, repeats, directory.now())
	}
}
