package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	configservice "github.com/openabstractions/abstraction-config/go/service"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstraction-identity/go/budget"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io/fs"
	"log/slog"
	"os"
	"os/user"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"

	asks "github.com/openabstractions/abstraction-asks/go"
	cas "github.com/openabstractions/abstraction-cas/go"
	configwire "github.com/openabstractions/abstraction-config/go/abstraction/config"
	credentials "github.com/openabstractions/abstraction-credentials/go"
	credservice "github.com/openabstractions/abstraction-credentials/go/service"
	"github.com/openabstractions/abstraction-facade/go-core/ownpublisher"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	"github.com/openabstractions/abstraction-facade/go/grants"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-identity/listen"
	"github.com/openabstractions/abstraction-identity/remote"
	inference "github.com/openabstractions/abstraction-inference/go"
	"github.com/openabstractions/abstraction-job/go/acceptanceprovider"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	rightsservice "github.com/openabstractions/abstraction-rights/go/authorization"
	routerservice "github.com/openabstractions/abstraction-router/go/service"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// Installation provenance and the marker that records it.
const (
	installationWhy       = "installation"
	defaultsMarkerFile    = "defaults-applied"
	defaultsMarkerProfile = "rights-defaults@1"
	maxDefaultsMarker     = 1 << 20
	installationAttempts  = 8
)

// runtimeRights is the runtime's rights decision policy in its state directory:
// the in-process decision point its resource services ask, the operator
// programs that administer it, and the installation rules those programs hold.
type runtimeRights struct {
	// allowsWake asks the runtime to complete the recorded operator Allows
	// again; nil without asks.
	allowsWake func()
	// allowsRemoved releases the waiting Allows of a removed program; nil
	// without asks.
	allowsRemoved func(name, program string) error
	// allowsReady reports whether the registrations are read, so a
	// completion judges the entries they hold; nil reads ready.
	allowsReady func() bool
	// pinMoves tells its followers when Rights moves an image pin.
	pinMoves pinMoves
	// keptWakes is the kept-wake record beside the rights file.
	keptWakes     *keptWakes
	keptWakesOnce sync.Once
	// startupCarried closes once the start's carry of earlier start
	// permits has run.
	startupCarried     chan struct{}
	startupCarriedOnce sync.Once
	// messageThreads reads the chats one chat exchanged messages with; nil
	// while messaging is not served.
	messageThreads func(context.Context, string, messageChat) ([]messageThreadPeer, error)
	// approvalWake charges telling application's chat of one action
	// approval to that app's hourly start setting; false refuses the wake.
	// nil wakes nobody.
	approvalWake func(ctx context.Context, application, askingProgram string, wake approvalWakeRow) bool
	// approvalAsked wakes the chats' message watches after an approval an
	// agent may answer is recorded, so the told chat reads it.
	approvalAsked func()
	// serviceEvent puts a service's record into one chat's inbox: account,
	// application and chat name the party, from the app whose act it is.
	// nil puts none.
	serviceEvent func(ctx context.Context, account, application, contextName, from string, e msg.ServiceEvent)
	// fullTools lists removed senders whose full-tools rules are still to go.
	fullTools *fullToolsRemovals
	// fullToolsSenderRegistered reports whether a sender app is registered;
	// nil knows no registry and refuses nothing.
	fullToolsSenderRegistered func(name string) bool
	// fullToolsSweep sweeps the full-tools rules after a lost removals
	// record once every registration is read; before that it does nothing.
	fullToolsSweep func(context.Context)
	// fullToolsProgramRegistered reports whether an app with program is
	// registered, on ctx; an error is an answer that could not be read. Nil
	// sweeps no receiving app.
	fullToolsProgramRegistered func(ctx context.Context, program string) (bool, error)
	// fullToolsQuestions withdraws the open full-tools questions whose
	// target match selects; nil withdraws nothing.
	fullToolsQuestions func(match func(subject, resource string) bool)
	// sourceRegistrations lists the declared sources for permission words;
	// nil knows none.
	// A read on ctx that could not finish reports false.
	sourceRegistrations func(ctx context.Context) ([]product.SourceRegistration, bool)
	// sourceTitleMemory keeps the last app title proven for each source.
	sourceTitleMemory *product.SourceTitleMemory
	// sourceAppTitles finds the apps that registered sources; nil knows
	// none.
	// unread hears each title that could not be read on ctx.
	sourceAppTitles func(ctx context.Context, unread func(error)) product.AppTitles

	// rolesRefreshFailed is the last logged outcome of the application
	// roles refresh, under rolesRefreshMu.
	rolesRefreshMu     sync.Mutex
	rolesRefreshFailed bool
	// stopDevTrust stops the watch of the development trust list folder.
	stopDevTrust func()
	// rightsRecovery wakes a caller whose decision met an unpublished host
	// binding or a policy change; nil without inference.
	rightsRecovery       *inferenceRightsRecovery
	adoptionPrivateState bool
	// fixtureRoaming is the roaming folder a private runtime's reset checks
	// read (resetRoaming); empty outside fixtures.
	fixtureRoaming          string
	adoptionReadPolicy      bool
	adoptionInitialize      bool
	adoptionReadPredecessor bool
	adoptionResetHeld       bool
	policyOutage            bool
	// unreadYet is why the decision state could not be read yet at this
	// start, or nil: the run follows a state that reads later and starts again
	// when it reads (followHeldStores, exit 7). A damaged state leaves it nil.
	unreadYet            error
	policy               *rights.DecisionPolicy
	automaticReceipts    automaticPermissionReceipts
	installedPredecessor func(context.Context) (*predecessorProviderRoster, error)
	path                 string
	marker               string
	owner                string
	kind                 string
	endpoint             string
	operators            []string
	operatorsSettled     sync.Once
	// packageImages lists the unsigned programs of engine package roots in
	// the administrator-only engines folder whose new image the registry
	// admitted (runtimeProviders.admittedPackageImages); nil lists none.
	packageImages func(context.Context) []admittedPackageImage
	panels        panelRoster
	applications  *applicationDirectory
	// savedKeyNamed reports whether account holds a saved key of that name;
	// the credentials composition sets it before the runtime serves.
	savedKeyNamed  func(account, name string) bool
	messagePairing *runtimePairingState
	// startCarries are the earlier start answers naming an app, carried in
	// the edit that moves the app's holder.
	startCarries             func(ctx context.Context, name string) ([]rights.RuleCarry, error)
	applicationRolesRequired bool
	// Current independent operator defaults are composed by the Config owner.
	// This lookup preserves its claim during provider cleanup; Rights still
	// decides every read and retains person edits/revocations.
	configReadDefault func(program, key string) bool
	// firstUse admits the first-use question for a not_granted spending
	// decision (runtime_asks.go) and returns the id of the question that is
	// pending for it, or "". Nil admits none. Assign before serving.
	firstUse func(ctx context.Context, subject rwire.Subject, publisher func() asks.Publisher, action, resource string) string
	// connectAsk admits or joins the app's connect question for a
	// registration that waits for its name, and reports whether it holds a
	// keep (runtime_connect_question.go). Nil admits none.
	connectAsk func(ctx context.Context, subject rwire.Subject, publisher func() asks.Publisher, name string, facts connectFacts) (string, bool)
	// awaitConnect waits for a connect question's answer; handled is false
	// for another question.
	awaitConnect func(ctx context.Context, id string) (allowed, handled bool)
	// awaitBook waits within ctx for the asks Book to take questions and
	// returns the cause it still takes none, or nil; a first use it leaves
	// without a question reads unavailable. Nil reads open.
	awaitBook func(context.Context) error
	// firstUseAnswered reports that the person answered a first-use
	// question of subject for action on resource.
	firstUseAnswered func(subject rwire.Subject, action, resource string) (bool, error)
	// installedHostOnce keeps the installed integrations' one answer of a
	// host's name question (integration_host_once.go).
	installedHostOnce installedHostOnce
	// adminConnectAnswer reports that an admin Connect entry answers a
	// program's name question the rights decision left not granted
	// (admin_connect.go).
	adminConnectAnswer func(ctx context.Context, program string) bool
	// firstUseHost admits a complete question for the host selection in ctx.
	firstUseHost func(ctx context.Context, subject rwire.Subject, publisher func() asks.Publisher, resource string, extension *asks.ExtensionDisplay) string
	// firstUseExtension is firstUse for a call a browser extension made
	// through the gateway window: the question targets
	// the browser program and names the extension beside it. Nil admits none.
	// Assign before serving.
	firstUseExtension func(ctx context.Context, subject rwire.Subject, publisher func() asks.Publisher, action, resource string, extension asks.ExtensionDisplay, paired bool) string
	// awaitQuestions waits for the first-use questions firstUse returned.
	// Nil waits for none. Assign before serving.
	awaitQuestions func(ctx context.Context, subject rwire.Subject, ids []string) bool
	// confirmAllowedQuestions reads the effect of this frame's settled Allow.
	confirmAllowedQuestions func(context.Context, rwire.Subject, []string, string) (bool, error)
	// pendingQuestions returns which of the first-use questions firstUse
	// returned are still pending about subject.
	// Nil names none. Assign before serving.
	pendingQuestions func(subject rwire.Subject, ids []string) ([]string, error)
	// changedProgramKept reports whether the person answered Allow to the
	// changed-program question about program at image.
	changedProgramKept func(program, image string) bool
	// changedProgramStands reports whether a changed-program question about
	// program at image stands: open, or answered Not now or Allow.
	changedProgramStands func(program, image string) bool
	// changedProgramWaiting lists the new images of program whose
	// changed-program question is open or answered Not now.
	changedProgramWaiting   func(program string) []string
	pendingQuestionsContext func(context.Context, rwire.Subject, []string) ([]string, error)
	// pairedInput admits the paired input-profile question a consuming request
	// raised. Nil admits none. Assign before serving.
	pairedInput            func(subject rwire.Subject, publisher func() asks.Publisher, resource string) string
	pairedInputWithContext func(context.Context, rwire.Subject, func() asks.Publisher, string) string
	// typedFirstUse admits a canonical service effect after a quiet missing
	// permit and returns the id of the question pending for it, or "".
	// Assign before serving; the Asks owner owns occurrence and consent lifecycle.
	typedFirstUse func(context.Context, rwire.PermissionEffect) string
	// turnedOff names the app the person turned off that alone holds a
	// program. Nil names none. Assign before serving.
	turnedOff          func(ctx context.Context, program string) (string, bool)
	providerSetupGuard func(context.Context, asks.PermissionRequest) (func() error, error)
	// peerElevated classifies a bound peer for the elevated-callers default
	// (runtime_elevated.go); nil is identity's bound attribute. Tests set it.
	peerElevated func(*identity.Peer) bool
	// shellElevated reports whether this account's desktop shell runs
	// elevated, so no Presenter can ask the person; nil reads
	// desktopShellElevated.
	shellElevated func() bool
	// elevated records what the elevated-callers default admitted.
	elevated elevatedAdmissions
	// changes is the operator change gate; nil until configureChanges.
	changes *rightsChanges
	// operatorDirect admits a peer's operator edits and answers as the
	// person's own. The shipped runtime leaves it nil, so only the Panel
	// window and its presenter edit directly; engine check's runtime admits
	// its own program (ownProgramPeer), and tests set it.
	operatorDirect func(*identity.Peer) bool
	// launcher is the process that started engine check's runtime
	// (--engine-check), the check itself, by its id and creation time; the
	// zero value on every other runtime.
	launcher identity.Process
	// engineCheck is set on engine check's own runtime, whose launcher is
	// its one editor: no Panel window, presenter,
	// exempt caller or person's question edits or answers there.
	engineCheck bool
	// composedChanges lets a test adjust the change gate once it is composed;
	// nil in the shipped runtime.
	composedChanges func(*rightsChanges)
	// serving recognizes the serving runtime process (runtime_serving.go).
	// Nil recognizes none: a rule the runtime wrote then admits no live
	// process of a runtime image beyond operator administration.
	serving func(*identity.Peer) bool
	// setup orders the policy's assign-before-sharing configuration
	// (definitions, installation actions, box-own proofs, StateRequired)
	// against the policy-file watch, which starts with inference and reads
	// the policy on each change (runtime_rights_recovery.go). A writer holds
	// it; the watch's read holds it shared through checkState.
	setup sync.RWMutex
	// boxOwn is the set of box applications whose boxes keep their own chats.
	boxOwn boxOwnState
}

// decideRemote maps the live paired key for each evaluation. The optional
// minimum is receiving configuration; no remote frame supplies this fence.
func (r *runtimeRights) decideRemote(ctx context.Context, peer remote.Peer, admit func(remote.Peer) error, action, resource, minimum string) rwire.Decision {
	if r == nil || r.policy == nil || r.owner == "" || ctx.Err() != nil {
		return rwire.Decision{Outcome: rwire.DecisionOutcomeUnavailable}
	}
	mapped, err := remote.SubjectOf(peer, admit)
	if err != nil {
		return rwire.Decision{Outcome: rwire.DecisionOutcomeForbidden}
	}
	ctx, cancel := decisionStep(ctx)
	defer cancel()
	return r.policy.DecideForAtLeastRevisionContext(ctx, rwire.Subject{Account: r.owner, Program: mapped.Program()}, action, resource, minimum).Decision
}

// installationRule is one exact rule an installation writes for each operator
// program.
type installationRule struct {
	Action   string `json:"action"`
	Resource string `json:"resource"`
}

// appliedRule is one installation rule the marker records as written once.
type appliedRule struct {
	Program  string `json:"program"`
	Action   string `json:"action"`
	Resource string `json:"resource"`
}

type defaultsMarker struct {
	Profile        string              `json:"profile"`
	Applied        []appliedRule       `json:"applied"`
	ConfigRemoved  []configRemovedRule `json:"config_removed,omitempty"`
	ProviderConfig []appliedRule       `json:"provider_config,omitempty"`
}

// composeRights opens the decision policy in the runtime's state directory, or
// returns nil when the runtime selected explicit endpoints without one. Every
// gated action is then unavailable: an absent policy is never permission.
func composeRights(options runtimeFlags) (*runtimeRights, error) {
	return composeRightsBeforeLoad(nil, options)
}

// rightsStartRead bounds the start's read of the permission list: the default
// call budget (ipc_default_call_budget_ms). The start is the caller, and
// nothing listens yet: a client meanwhile hears the runtime not ready and
// tries again, as the presenter does every runtimeRetry.
const rightsStartRead = listen.DefaultFrameTimeout

func composeRightsBeforeLoad(start context.Context, options runtimeFlags) (retained *runtimeRights, _ error) {
	state, err := credentialsState(options)
	if err != nil || state == "" {
		return nil, err
	}
	if !filepath.IsAbs(state) {
		return nil, errors.New("rights: absolute state directory required")
	}
	_, endpoint, _, err := credentialsEndpoints(options)
	if err != nil {
		return nil, err
	}
	account, err := user.Current()
	if err != nil || account.Uid == "" {
		return nil, fmt.Errorf("rights: runtime account unavailable: %w", err)
	}
	operators, panels, err := operatorPrograms(options)
	if err != nil {
		return nil, err
	}
	r := &runtimeRights{owner: account.Uid, kind: "posix", endpoint: endpoint, operators: operators, panels: panels, adoptionPrivateState: options.stateDir != "", fixtureRoaming: options.resetRoaming,
		path: rightsDecisionPath(state), marker: filepath.Join(state, "rights", defaultsMarkerFile)}
	defer func() {
		if retained == nil {
			r.close()
		}
	}()
	if runtime.GOOS == "windows" {
		r.kind = "windows"
	}
	if options.stateDir == "" && options.isolated == "" {
		r.installedPredecessor = readInstalledProviderPredecessor
	}
	if start != nil {
		if err := r.beginAutomaticPermissionAdoption(start); err != nil {
			return nil, err
		}
	}
	catalog, definitionErr := grants.SelectorPermissionDefinitions(grants.SelectorServices{})
	if definitionErr != nil {
		return nil, definitionErr
	}
	if start == nil || r.adoptionInitialize {
		if err := os.MkdirAll(filepath.Dir(r.path), 0o700); err != nil {
			return nil, err
		}
	}
	// The start reads the permission list within one read step of the
	// default call budget: a file another program holds for a few seconds
	// opens in this start.
	read := start
	if start != nil {
		var cancelRead context.CancelFunc
		read, cancelRead = budget.Within(start, rights.DecisionReadBudget, rightsStartRead)
		defer cancelRead()
	}
	if start == nil {
		r.policy, err = rights.LoadDecisionPolicyWithDefinitions(r.path, rwire.ResourceActions, catalog)
		if r.policy == nil {
			return nil, err
		}
	} else if r.adoptionReadPolicy || r.adoptionInitialize {
		r.policy, err = rights.LoadDecisionPolicyWithDefinitionsContext(read, r.path, rwire.ResourceActions, catalog)
		if r.policy == nil {
			return nil, err
		}
	}
	if start != nil {
		if r.policy != nil && r.adoptionReadPolicy {
			r.policy.StateRequired = true
			if err == nil {
				err = r.policy.CheckState(read)
			}
		}
		if r.policy == nil || err != nil {
			cause := "the account could not be adopted, so no policy was loaded"
			if err != nil {
				cause = err.Error()
			}
			r.policyOutage = true
			if r.policy == nil {
				r.policy = &rights.DecisionPolicy{StateRequired: true, Definitions: catalog}
			}
			r.policy.StateRequired = true
			// Close seals decision and edit admission for this start. A file
			// restored after the startup check is first used on a new start.
			r.policy.Close()
			if err != nil && notReadYet(err) {
				// A held file: the run follows it and starts again once it reads.
				r.unreadYet = err
			} else {
				slog.Warn("rights: decision state unavailable at startup; rights stay off for this run", "cause", cause)
			}
			err = nil
		} else if r.adoptionReadPredecessor {
			r.adoptPriorPermissionTargets(start)
		}
		if !r.policyOutage && r.automaticReceipts.adoptionPending.Load() {
			if r.adoptionResetHeld {
				slog.Warn("rights: permission adoption held. Check for an unfinished factory reset")
			} else {
				slog.Warn("rights: automatic permission adoption awaits prior registration evidence")
			}
		}
	}
	r.policy.Logger = slog.Default()
	r.startupCarried = make(chan struct{})
	r.kept()
	r.policy.OwnPublisher = ownRuntimePublisher
	r.policy.PinMoved = r.pinMoves.moved
	// A signer found revoked in the background reaches every live holder
	// now: remembered publishers go and each holder decides again.
	policy := r.policy
	signerRevocationChecks.onRevokedSigner(func() {
		if err := policy.IdentityChanged(); err != nil {
			slog.Warn("rights: a revoked signer's live holders were not all decided again", "error", err)
		}
	})
	if !r.policyOutage {
		r.policy.UseIntegrityRecord(integrityRecordPath(state))
	}
	r.policy.MetaHolder = r.refuseAnswerer
	r.policy.ResourceFamily = startPermitFamily
	if start != nil && !r.policyOutage {
		// Answering rights persist; enrollments written with the
		// former 30-day lapse lose it. A failed repair is retried next start.
		if repairErr := r.policy.PersistAnsweringRights(start); repairErr != nil {
			slog.Warn("rights: answering rights repair failed", "error", repairErr)
		}
	}
	if start != nil && !r.policyOutage {
		// Permits follow an app's update to its package address or its new version folder
		// before integration discovery reads them.
		r.carryProgramPermits(start)
	}
	r.policy.BeforeRemoval = r.recordAutomaticPermissionRemoval
	r.stopDevTrust = followDevTrust(start)
	// Linux programs signed with OA's release certificate stand as OA's.
	identity.SetReleaseSigner(ownpublisher.LinuxReleaseAnchor())
	r.serving = runtimeServingProcess(func(err error) { slog.Warn(err.Error()) })
	// Account-wide defaults: every
	// program of this account may register itself, ask, announce, notify and
	// download unless its own rule or the switch says otherwise. A script host
	// never receives one; a remote peer's mapped namespace is another account.
	if !r.policyOutage {
		if configureErr := r.policy.ConfigureDefaults(r.owner, r.accountDefaults(), defaultExcluded); configureErr != nil {
			return nil, configureErr
		}
	}
	r.operatorDirect = testOperatorDirect
	r.engineCheck = options.engineCheck
	if options.engineCheck && r.operatorDirect == nil {
		// A launcher whose creation time cannot be read, or a process that
		// started after this runtime and reuses the launcher's id, edits
		// nothing here.
		if launcher, err := identity.ParentProcess(); err != nil {
			slog.Warn("engine check: no launcher", "error", err)
		} else {
			r.launcher = launcher
		}
		r.operatorDirect = r.ownProgramPeer
	}
	if options.composedRights != nil {
		options.composedRights(r)
	}
	return r, err
}

// ownProgramPeer admits, as the person's own operator, the process that
// started this runtime when it runs the runtime's own program under this
// account outside every box. Only engine check's runtime sets it: that isolated runtime is the check's,
// started by the check from its own program, and the check writes its test
// rules and its package's declaration there as its operator. Its policy
// governs that runtime's state folder alone, which the check removes when it
// ends; the person's runtime and every other isolated one keep RIGHTS-O17.
// The launcher is named by its process instance, read when this runtime
// starts and compared by identity.SameProcessInstance, so a later
// process that reuses the id is not the launcher.
func (r *runtimeRights) ownProgramPeer(peer *identity.Peer) bool {
	if peer == nil || len(r.operators) == 0 || r.launcher.PID <= 1 || r.launcher.StartTime.IsZero() && r.launcher.Generation == 0 {
		return false
	}
	if _, boxed := identity.BoxSubjectOf(peer); boxed {
		return false
	}
	process, err := peer.Process.AtLeast(identity.ProofBound)
	if err != nil || identity.SameProcessInstance(process, r.launcher) != nil {
		return false
	}
	subject, err := credservice.SubjectFromPeer(peer)
	return err == nil && subject.Account == r.owner && !identity.ValidOneBoxSubject(subject.Program) && oasetup.SamePrograms(subject.Program, r.operators[0])
}

// testOperatorDirect is this package's tests' default for operatorDirect:
// fixtures written before change requests keep their direct operator edits,
// and the tests of the change gate clear it per runtime (composedRights). The
// shipped runtime never sets it; nothing outside this package's tests can.
var testOperatorDirect func(*identity.Peer) bool

// defaultExcluded is the one program rule for account-wide defaults, read
// from identity alone: a program identity reads as running foreign code
// (ClassifyProgram's RunsForeignCode), whose grant would cover every script
// it runs, receives none. Shared interpreters are among them, and so is an
// image carrying an interpreter's command-line entry point, such as python3
// copied under another name. A shared command-line client on identity's
// reviewed list (curl, wget) acts for whoever runs it and receives none
// either (ScriptHostProgram).
func defaultExcluded(s rwire.Subject) bool {
	return identity.ClassifyProgram(s.Program, identity.Code{}).RunsForeignCode ||
		identity.ScriptHostProgram(s.Program, identity.Code{})
}

// accountDefaults is the facade's runtime defaults, the agent-messages
// default: the person's one switch for messages between their kept agents,
// off until they turn it on, covering only the current kept-agent class
// (agentMessageCovered), and the elevated-callers default: on after a fresh
// install, covering an elevated local native peer of this account.
func (r *runtimeRights) accountDefaults() []rights.AccountDefault {
	return append(grants.RuntimeAccountDefaults(),
		rights.AccountDefault{Name: rights.DefaultAgentMessages, Action: ActionApplicationMessage, EveryResource: true, Off: true, Covers: r.agentMessageCovered},
		r.elevatedCallers())
}

// agentMessageCovered is the agent-messages default's class: the subject is
// the program of one enrolled agent application (an OA agent connector's
// helper, as the messaging facts record it) and resource names another one.
// It reads the published messaging facts, or while a registration write has
// cleared them the last facts prepared (applicationDirectory.agentClass), so
// a message accepted under the switch is not refused by a routine
// registration write. It opens nothing but file identities, so it is safe
// under the policy CAS. Current membership of each party stays checked by
// the messaging owners (messageSendTargetEligible and the progress pass).
// Before any facts were prepared the class is empty and the person is asked.
func (r *runtimeRights) agentMessageCovered(_ context.Context, s rwire.Subject, resource string) bool {
	name, ok := messageApplicationResource(resource)
	if !ok || r.applications == nil || !identity.ValidSubjectProgram(s.Program) {
		return false
	}
	var facts *messagePartyFacts
	if roles := r.applications.roles.Load(); roles != nil {
		facts = roles.messaging
	}
	if facts == nil {
		facts = r.applications.agentClass.Load()
	}
	if facts == nil || facts.owner != r.owner {
		return false
	}
	// The subject's file identity is read at most once per decision.
	program := identity.NormalizeSubjectProgram(s.Program)
	key, keyed := "", false
	subjectKey := func() string {
		if !keyed {
			key, keyed = identity.ProgramKey(program), true
		}
		return key
	}
	sender, receiver := false, false
	for _, agent := range facts.agents {
		other := identity.NormalizeSubjectProgram(agent.program)
		same := fileid.SubjectPlace(other).SameSubject(fileid.SubjectPlace(program), nil, subjectKey)
		if agent.name == name {
			if same {
				return false
			}
			receiver = true
		} else if same {
			sender = true
		}
	}
	return sender && receiver
}

// prepareAgentMessageClass publishes the messaging facts the agent-messages
// default reads when a registration write cleared them. Call it outside Book,
// directory and policy locks; a failure leaves the class empty.
func (r *runtimeRights) prepareAgentMessageClass(ctx context.Context) {
	if r == nil || r.applications == nil {
		return
	}
	//unchecked: best effort; the decision without facts covers nothing and asks
	_, _ = r.applications.currentMessagingFacts(ctx)
}

// refuseAnswerer refuses enrolling an operator program or a program that
// runs foreign code as the answerer for every app: optional Stop cleanup takes permits the answerer set, and an
// operator sets the person's own rules; every script a script host runs, or
// any code a Bun standalone executable that honours BUN_BE_BUN is handed,
// would answer. The foreign-code part is the answerer rule's own
// (asks.AnswererRule), so an enrollment the rule would always refuse is never
// written.
func (r *runtimeRights) refuseAnswerer(s rwire.Subject) error {
	if s.Account != r.owner {
		return rights.ErrMetaHolder
	}
	if r.isOperator(s.Program) {
		return rights.ErrMetaHolder
	}
	if _, err := r.answererCheck(s.Account, s.Program, asks.Publisher{}); err != nil {
		if errors.Is(err, rights.ErrMetaHolderUnavailable) {
			return err
		}
		return rights.ErrMetaHolder
	}
	return nil
}

// answererCheck reads only immutable directory facts. It is safe under policy
// CAS and Asks guards; refreshing is an outer operation under the caller's ctx.
func (r *runtimeRights) answererCheck(account, program string, publisher asks.Publisher) (*asks.AnswerCheck, error) {
	var hosts []asks.DeclaredHost
	if r.applications == nil && r.applicationRolesRequired {
		return nil, rights.ErrMetaHolderUnavailable
	}
	if r.applications != nil {
		roles := r.applications.roles.Load()
		if roles == nil {
			return nil, rights.ErrMetaHolderUnavailable
		}
		hosts = roles.hosts
	}
	return r.answererRule().AnswererWithDeclaredHosts(account, program, publisher, hosts)
}

// Actual runtime startup arms this before fallible application joins. Generic
// standalone policy composition keeps its existing optional nil semantics.
func (r *runtimeRights) requireApplicationRoles() {
	if r == nil || r.policy == nil {
		return
	}
	r.applicationRolesRequired = true
	if r.applications != nil {
		r.applications.roles.Store(nil)
	}
	r.applications = nil
	r.policy.RefreshMetaHolder = r.refreshApplicationRoles
}

func (r *runtimeRights) refreshApplicationRoles(ctx context.Context) error {
	err := r.readApplicationRoles(ctx)
	if ctx.Err() == nil {
		r.noteRolesRefresh(err)
	}
	return err
}

func (r *runtimeRights) readApplicationRoles(ctx context.Context) error {
	if r.applications == nil {
		return rights.ErrMetaHolderUnavailable
	}
	if err := r.applications.refreshRoles(ctx); err != nil {
		return fmt.Errorf("application roles: %w", err)
	}
	if err := r.applications.refreshMessageParties(ctx); err != nil {
		return fmt.Errorf("message parties: %w", err)
	}
	r.refreshMessagePeerFacts(ctx)
	return nil
}

// noteRolesRefresh writes one log line each time the application roles
// refresh changes between failing and succeeding.
func (r *runtimeRights) noteRolesRefresh(err error) {
	r.rolesRefreshMu.Lock()
	defer r.rolesRefreshMu.Unlock()
	failed := err != nil
	if failed == r.rolesRefreshFailed {
		return
	}
	r.rolesRefreshFailed = failed
	if failed {
		slog.Warn("rights: application roles refresh failed", "error", err)
	} else {
		slog.Info("rights: application roles refresh recovered")
	}
}

// answererRule is the asks answerer rule composed with this runtime's facts:
// its account, its own program and the operator programs (asks
// AnswererRule).
func (r *runtimeRights) answererRule() asks.AnswererRule {
	return asks.AnswererRule{Account: r.owner, Runtime: r.self().Program, Operators: r.operators}
}

// self is the runtime's own subject, the setter of installation rules.
func (r *runtimeRights) self() rwire.Subject {
	return rwire.Subject{Account: r.owner, Program: r.operators[0]}
}

// isOperator compares program with each operator program the way subject
// programs compare everywhere else (identity.SameSubjectProgram): by file
// identity when both exist.
func (r *runtimeRights) isOperator(program string) bool {
	return slices.ContainsFunc(r.operators, func(operator string) bool { return identity.SameSubjectProgram(operator, program) })
}

// panelRoster records the exact installed and explicitly admitted isolated
// Panel files. Reserved locations can gain their own images after startup.
type panelRoster struct {
	images []fileid.Handle
	// imagePaths are the paths images were opened from, index for index.
	imagePaths []string
	reserved   []string
	// presenters are the installed Asks presenter's images: the program that
	// draws the person-only popups for the Panel, and
	// presenterPaths the paths they were opened from.
	presenters     []fileid.Handle
	presenterPaths []string
	// configured are the Panel paths this runtime is configured with, the
	// installed name beside an installed runtime and the isolated Panel,
	// whether or not their images opened at start. Only a recorded Allow's
	// setter reads them, and only after the image opens and passes the
	// Panel checks; live calls use images.
	configured []configuredPanel
}

// configuredPanel is one configured Panel path and whether a file was at
// it when the runtime started.
type configuredPanel struct {
	path    string
	present bool
}

// setterPanel names the Panel for a recorded Allow that kept no operator:
// the first Panel image held since start, else the first configured Panel
// path whose image opens now and passes the same checks as at start.
// configured reports whether any Panel is configured: a path with no file
// at start and none now, a definite answer, configures none.
func (r *runtimeRights) setterPanel(ctx context.Context) (string, bool) {
	if len(r.panels.imagePaths) > 0 {
		return r.panels.imagePaths[0], true
	}
	configured := false
	for _, c := range r.panels.configured {
		program := c.path
		if _, err := os.Stat(program); !c.present && errors.Is(err, fs.ErrNotExist) {
			continue
		}
		configured = true
		held, err := openPanelImage(ctx, fileid.Self, program, fileid.FollowLocalLinks)
		if err != nil {
			continue
		}
		excluded := r.panels.excludes(ctx, held.FileID())
		held.Close()
		if !excluded {
			return identity.CanonicalProgramPath(program), true
		}
	}
	return "", configured
}

// currentImage reports whether image is one of held and is still the file at
// that one's path. The runtime holds each image open, and a file opened with
// delete sharing can be renamed away and replaced in a user-writable install
// folder; the moved original then fails closed, as does any image no longer at
// its path. program, the path the caller's image was opened from, must be
// that held path by name (product.SameProgram): a hard link to the image
// under another name fails, and the installed name keeps working.
func currentImage(ctx context.Context, image fileid.FileID, program string, held []fileid.Handle, paths []string) bool {
	for i, h := range held {
		if !image.Equal(h.FileID()) || i >= len(paths) || !product.SameProgram(program, paths[i]) {
			continue
		}
		now, err := panelImage(ctx, fileid.Self, paths[i], fileid.FollowLocalLinks)
		if err == nil && image.Equal(now) {
			return true
		}
	}
	return false
}

func openPanelImage(ctx context.Context, peer fileid.Peer, program string, links fileid.Links) (fileid.Handle, error) {
	held, err := fileid.Open(ctx, peer, program, fileid.Options{Links: links})
	if err != nil {
		return fileid.Handle{}, err
	}
	id := held.FileID()
	info, err := held.File().Stat()
	if err != nil {
		return fileid.Handle{}, errors.Join(err, held.Close())
	}
	if !info.Mode().IsRegular() || id.Durability() != fileid.Persistent {
		return fileid.Handle{}, errors.Join(errors.New("the Panel image needs a persistent identity of a regular local file"), held.Close())
	}
	return held, nil
}

func panelImage(ctx context.Context, peer fileid.Peer, program string, links fileid.Links) (fileid.FileID, error) {
	held, err := openPanelImage(ctx, peer, program, links)
	if err != nil {
		return fileid.FileID{}, err
	}
	defer held.Close()
	return held.FileID(), nil
}

func (p panelRoster) contains(image fileid.FileID) bool {
	return slices.ContainsFunc(p.images, func(held fileid.Handle) bool { return image.Equal(held.FileID()) })
}

func (p *panelRoster) close() {
	for _, held := range append(p.images, p.presenters...) {
		held.Close()
	}
	p.images, p.presenters, p.imagePaths, p.presenterPaths = nil, nil, nil, nil
}

func (r *runtimeRights) close() {
	if r != nil {
		if r.stopDevTrust != nil {
			r.stopDevTrust()
		}
		r.flushAutomaticReceipts(context.Background())
		r.reportAutomaticReceiptFailure()
		r.panels.close()
	}
}

func (p panelRoster) excludes(ctx context.Context, image fileid.FileID) bool {
	for _, program := range p.reserved {
		if reserved, err := panelImage(ctx, fileid.Self, program, fileid.FollowLocalLinks); err == nil && image.Equal(reserved) {
			return true
		}
	}
	return false
}

// presenterWithheld are the operator installation rules the question
// presenter does not hold.
var presenterWithheld = map[string]bool{routerservice.ActionResidentLoad: true, routerservice.ActionResidentUnload: true,
	storageservice.OperatorReadAction: true}

// isPanel matches a stored program subject against this runtime's admitted
// native images. At live ingress, isPanelPeer also requires the peer view.
func (r *runtimeRights) isPanel(program string) bool {
	return r.matchesPanel(context.Background(), fileid.Self, program, fileid.FollowLocalLinks)
}

func (r *runtimeRights) isPanelPeer(ctx context.Context, peer *identity.Peer) bool {
	if boxedPeer(peer) {
		return false
	}
	path, err := peer.Path.AtLeast(listen.Program.Path)
	return err == nil && r.matchesPanel(ctx, peer, path, fileid.RefuseLinks)
}

// boxedPeer reports a peer whose user runs in an operating-system container,
// an OA box among them. A boxed process that starts the
// Panel's or the presenter's image is the box, never the person's window.
func boxedPeer(peer *identity.Peer) bool {
	if peer == nil {
		return true
	}
	// A user below the kernel's proof, an anonymous pipe client among them,
	// cannot show it is outside a box and counts as boxed.
	u, err := peer.User.AtLeast(identity.ProofKernel)
	return err != nil || u.Container.In()
}

// panelOnlyKeys are the configuration keys only the person's Panel edits:
// a store root names a folder the storage inventory reads as a store.
var panelOnlyKeys = map[string]bool{"storage.local_store_roots": true}

// errNotPanelKeyEditor refuses a change of a Panel-only key by another
// program.
var errNotPanelKeyEditor = errors.New("runtime: only the Panel changes this setting")

// panelOnlyConfigKeys refuses a typed replacement that changes a Panel-only
// key unless the caller is the person's Panel by file identity. Other keys
// stay with the configuration edit rule.
func (r *runtimeRights) panelOnlyConfigKeys() configservice.KeyEditPolicy {
	return func(ctx context.Context, peer *identity.Peer, key string) error {
		if !panelOnlyKeys[key] || r.isPanelPeer(ctx, peer) {
			return nil
		}
		return errNotPanelKeyEditor
	}
}

// errNotPanelLogReader refuses the person's memory read to every caller but
// the Panel.
var errNotPanelLogReader = errors.New("runtime: only the Panel reads every application's memory")

// panelLogReads admits the person's Panel to read every application's records
// in memory. The
// caller must be an admitted Panel image by file identity, and its whole-history
// read must be permitted, which a typed application-log block refuses.
// Other operator programs, the CLI among them, read only their own
// records or under an application-log rule: they print what they read, and
// memory records exist in no file the caller could read itself.
func (r *runtimeRights) panelLogReads(history func(context.Context, *identity.Peer) error) func(context.Context, *identity.Peer) error {
	if r == nil || history == nil {
		return nil
	}
	return func(ctx context.Context, peer *identity.Peer) error {
		if !r.isPanelPeer(ctx, peer) {
			return errNotPanelLogReader
		}
		// The decision names the reading process (runtime_serving.go).
		return history(withCallerPeer(ctx, peer), peer)
	}
}

// isPresenterPeer matches a live peer against the installed Asks presenter's
// image, by file identity, refusing links, as isPanelPeer does.
func (r *runtimeRights) isPresenterPeer(ctx context.Context, peer *identity.Peer) bool {
	if len(r.panels.presenters) == 0 || boxedPeer(peer) {
		return false
	}
	path, err := peer.Path.AtLeast(listen.Program.Path)
	if err != nil {
		return false
	}
	return r.matchesPresenter(ctx, peer, path, fileid.RefuseLinks)
}

// matchesPresenter reports whether program, opened for peer, is the
// installed Asks presenter image this runtime holds, by file identity. It is
// the one check behind isPresenterPeer and the Presenter's declarer standing.
func (r *runtimeRights) matchesPresenter(ctx context.Context, peer fileid.Peer, program string, links fileid.Links) bool {
	if len(r.panels.presenters) == 0 {
		return false
	}
	image, err := panelImage(ctx, peer, program, links)
	return err == nil && currentImage(ctx, image, program, r.panels.presenters, r.panels.presenterPaths)
}

func (r *runtimeRights) matchesPanel(ctx context.Context, peer fileid.Peer, program string, links fileid.Links) bool {
	if len(r.panels.images) == 0 {
		return false
	}
	image, err := panelImage(ctx, peer, program, links)
	return err == nil && currentImage(ctx, image, program, r.panels.images, r.panels.imagePaths) && !r.panels.excludes(ctx, image)
}

// authorizeOperator admits the operator programs of this account. A process
// inside an OA box is never one, whatever its image: the rights operator, the asks operator
// doors, machines@1 and the configuration key-read proof refuse it here.
func (r *runtimeRights) authorizeOperator(_ context.Context, peer *identity.Peer) error {
	if _, boxed := identity.BoxSubjectOf(peer); boxed {
		return rightsservice.ErrOperatorForbidden
	}
	subject, err := credservice.SubjectFromPeer(peer)
	if err != nil || subject.Account != r.owner || identity.ValidOneBoxSubject(subject.Program) || !r.isOperator(subject.Program) {
		return rightsservice.ErrOperatorForbidden
	}
	return nil
}

// decider is the in-process decision point, or nil without a policy. It
// decides through the policy and admits first-use questions (Require).
func (r *runtimeRights) decider() host.Decider {
	if r == nil {
		return nil
	}
	return r
}

// checkState is the policy's CheckState, read after any configuration in
// progress has finished.
func (r *runtimeRights) checkState(ctx context.Context) error {
	r.setup.RLock()
	defer r.setup.RUnlock()
	return r.policy.CheckState(ctx)
}

// install registers the composed capabilities' actions, then writes each
// installation rule an operator program has not received before and records it
// in the marker. A rule the person revoked is never written again, and an
// existing rule on the same target, a deny included, is left as it is. From
// then on the policy file is required: a removed file is an outage.
func (r *runtimeRights) install(actions []string, rules []installationRule) error {
	return r.installContext(context.Background(), actions, rules)
}

// installContext is install bounded by ctx: the runtime's start passes its
// own context, so a cancelled start stops the installation's writes.
func (r *runtimeRights) installContext(ctx context.Context, actions []string, rules []installationRule) error {
	if r.policyOutage {
		return rights.ErrDecisionStateMissing
	}
	// An installation may create the policy and then stop on a later rule.
	// Its absence must remain an outage on every return path.
	if !r.policy.StateRequired {
		defer func() {
			if _, err := os.Stat(r.path); err == nil {
				r.setup.Lock()
				r.policy.StateRequired = true
				r.setup.Unlock()
			}
		}()
	}
	// The marker exists before this installation can create the policy file
	// (RegisterAction creates it), so a concurrent installation never reads
	// that new file as one made before the marker.
	_, markerErr := r.startMarker()
	if !r.mayRegisterActions(markerErr) {
		return markerErr
	}
	// One edit registers the whole catalogue: a fresh account's first start
	// writes the policy once, not once per action.
	registerErr := r.policy.RegisterActions(actions)
	if registerErr != nil && !errors.Is(registerErr, rights.ErrCatalogueFull) {
		return errors.Join(markerErr, fmt.Errorf("rights: register the runtime's actions: %w", registerErr))
	}
	if markerErr != nil {
		return markerErr
	}
	if registerErr != nil {
		registered, err := r.policy.Catalogue()
		if err != nil {
			return errors.Join(registerErr, err)
		}
		for _, action := range actions {
			if !slices.Contains(registered, action) {
				slog.Warn("rights: installation action did not fit", "action", action)
			}
		}
		rules = slices.DeleteFunc(slices.Clone(rules), func(rule installationRule) bool {
			return !slices.Contains(registered, rule.Action)
		})
	}
	r.settleOperatorImages(ctx)
	var edits []rwire.PolicyRule
	for _, program := range r.operators {
		held := rules
		if r.matchesPresenter(ctx, fileid.Self, program, fileid.FollowLocalLinks) {
			held = slices.DeleteFunc(slices.Clone(held), func(rule installationRule) bool { return presenterWithheld[rule.Action] })
		}
		if !slices.ContainsFunc(r.panels.imagePaths, func(panel string) bool { return identity.SameSubjectProgram(panel, program) }) {
			// Deleting what a download kept cannot be undone: only the
			// Panel window holds it by installation.
			held = slices.DeleteFunc(slices.Clone(held), func(rule installationRule) bool { return rule.Action == host.DownloadPartialDeleteAction })
		}
		r.returnOperatorRules(ctx, program, held)
		edits = append(edits, r.permissionRules(program, held)...)
	}
	edit := rights.RuleEdit{By: r.self(), Why: installationWhy}
	batchErr := r.ensureAutomaticPermissions(ctx, edits, edit)
	if batchErr == nil || ctx.Err() != nil || len(edits) < 2 {
		return batchErr
	}
	// One edit writes the batch; when it is refused, each rule is written on
	// its own, so a refused rule logs its cause and the others stand. The start fails only when no rule stands.
	var errs []error
	for _, rule := range edits {
		if err := r.ensureAutomaticPermissions(ctx, []rwire.PolicyRule{rule}, edit); err != nil {
			slog.Warn("rights: installation rule refused", "program", rule.Subject.Program, "action", rule.Action, "resource", rule.Resource, "error", err)
			errs = append(errs, err)
		}
	}
	if len(errs) == len(edits) {
		return errors.Join(errs...)
	}
	return nil
}

// settleOperatorImages drops, once per start and before the first permit this
// start writes, the permits an operator program held for the file an update
// replaced. Otherwise the start finds them in place and writes none, and the
// program's first check removes them for the rest of the session.
func (r *runtimeRights) settleOperatorImages(ctx context.Context) {
	if r.policyOutage {
		return
	}
	r.operatorsSettled.Do(func() {
		for _, program := range r.operators {
			if _, err := r.policy.SettleOwnProgramImage(ctx, rwire.Subject{Account: r.owner, Program: program}); err != nil {
				slog.Warn("rights: an updated operator's permits could not be settled; its first check asks again", "program", program, "err", err)
			}
		}
		r.settlePackageImages(ctx)
	})
}

// settlePackageImages moves the image pin of each unsigned engine package
// program the registry admitted after an update to exactly that image, so
// its permits stay. It runs at a start, beside the operators, and after an
// installation pass that rebound such a program while the runtime runs. The
// pin moves only while the registry still admits the same file.
func (r *runtimeRights) settlePackageImages(ctx context.Context) {
	if r == nil || r.policyOutage || r.packageImages == nil {
		return
	}
	for _, image := range r.packageImages(ctx) {
		program := rights.ConnectProgram{Path: image.program, SHA256: image.digest, Size: image.size, Code: identity.Code{}, Proof: identity.ProofUnsigned}
		moved, err := r.policy.PinConnectedImage(ctx, program, image.admitted)
		switch {
		case err != nil:
			slog.Warn("rights: an updated engine package's permits could not be settled; its first check asks again", "program", image.program, "err", err)
		case moved:
			slog.Info("rights: an updated unsigned engine package in the administrator-only engines folder keeps its permits", "program", image.program, "image", image.digest[:12])
		}
	}
}

// returnOperatorRules gives an operator program back the rules a publisher
// move took from its path, and logs the repair or its failure.
func (r *runtimeRights) returnOperatorRules(ctx context.Context, program string, rules []installationRule) {
	changed, err := r.policy.ReturnOwnProgram(ctx, rwire.Subject{Account: r.owner, Program: program}, r.permissionRules(program, rules), registeredApplicationRule)
	switch {
	case err != nil:
		slog.Warn("rights: could not return an operator's rules from its publisher subject", "program", program, "err", err)
	case changed:
		slog.Info("rights: returned an operator's rules from its publisher subject", "program", program)
	}
}

func (r *runtimeRights) mayRegisterActions(markerErr error) bool {
	if markerErr == nil {
		return true
	}
	if r.automaticReceipts.adoptionChecked.Load() {
		// Only a previously readable policy may register actions without a
		// working marker. StateRequired also guards the locked save.
		return r.adoptionReadPolicy && r.policy.StateRequired
	}
	var invalid invalidMarkerError
	return errors.As(markerErr, &invalid)
}

// installFor writes the same rules for programs that are not operators: a
// declared provider's own program, which needs a rule of its own because the
// runtime launches it and it then acts as itself. A rule the person revoked is
// never written again, and an existing rule on the same target is left as it
// is.
func (r *runtimeRights) installFor(ctx context.Context, programs []string, rules []installationRule) error {
	if r == nil || len(programs) == 0 || len(rules) == 0 {
		return nil
	}
	// As in install: the marker exists before a rule written here can
	// create the policy file.
	if _, err := r.startMarker(); err != nil {
		return err
	}
	r.settleOperatorImages(ctx)
	var edits []rwire.PolicyRule
	for _, program := range programs {
		edits = append(edits, r.permissionRules(program, rules)...)
	}
	return r.ensureAutomaticPermissions(ctx, edits, rights.RuleEdit{By: r.self(), Why: installationWhy})
}

// permitOperators writes a missing operator permission once. A later self
// registration keeps the person's removal and any existing rule.
func (r *runtimeRights) permitOperators(ctx context.Context, rules []installationRule, why string) error {
	r.settleOperatorImages(ctx)
	var edits []rwire.PolicyRule
	for _, program := range r.operators {
		edits = append(edits, r.permissionRules(program, rules)...)
	}
	return r.ensureAutomaticPermissions(ctx, edits, rights.RuleEdit{By: r.self(), Why: why})
}

// setRuleOnce writes one permit rule with why at the current revision, unless a
// rule on that target already exists.
func (r *runtimeRights) setRuleOnce(subject rwire.Subject, rule installationRule, why string) error {
	permit := true
	for attempt := 0; attempt < installationAttempts; attempt++ {
		existing := r.policy.ReadRule(subject, rule.Action, rule.Resource)
		switch existing.Outcome {
		case rwire.RuleReadOutcomeFound, rwire.RuleReadOutcomeExpired:
			return nil
		case rwire.RuleReadOutcomeUnknown:
		default:
			return fmt.Errorf("rights: installation rule %s on %s for %s: read %s", rule.Action, rule.Resource, subject.Program, existing.Outcome)
		}
		edit, err := r.policy.ChangeRule(existing.Revision, subject, rule.Action, rule.Resource,
			rights.RuleEdit{Permit: &permit, By: r.self(), Why: why}, func() error { return nil })
		if err != nil {
			return fmt.Errorf("rights: installation rule %s on %s for %s: %w", rule.Action, rule.Resource, subject.Program, err)
		}
		switch edit.Outcome {
		case rwire.PolicyEditOutcomeApplied:
			return nil
		case rwire.PolicyEditOutcomeConflict:
			continue
		}
		return fmt.Errorf("rights: installation rule %s on %s for %s: %s", rule.Action, rule.Resource, subject.Program, edit.Outcome)
	}
	return fmt.Errorf("rights: installation rule %s on %s for %s: policy kept changing", rule.Action, rule.Resource, subject.Program)
}

func (r *runtimeRights) readMarker() (defaultsMarker, error) {
	return r.readMarkerContext(context.Background())
}

func (r *runtimeRights) readMarkerContext(ctx context.Context) (defaultsMarker, error) {
	data, err := cas.ReadLimitContext(ctx, r.marker, maxDefaultsMarker)
	if err != nil {
		return defaultsMarker{}, fmt.Errorf("rights: %s: %w", defaultsMarkerFile, err)
	}
	return r.decodeMarker(data)
}

func (r *runtimeRights) decodeMarker(data []byte) (defaultsMarker, error) {
	if data == nil {
		return defaultsMarker{}, nil
	}
	invalid := invalidMarkerError{path: r.marker}
	if len(data) > maxDefaultsMarker {
		return defaultsMarker{}, invalid
	}
	// As with the application schema reader, use the generated opaque JSON
	// decoder to check syntax, including duplicate members and Unicode
	// escapes, without interpreting the record as a call.
	raw := append([]byte(`{"application":"schema","instance":"schema","tool":"schema","arguments":`), data...)
	if _, err := appmodel.DecodeGatewayCall(append(raw, '}')); err != nil {
		return defaultsMarker{}, invalid
	}
	var marker defaultsMarker
	if err := json.Unmarshal(data, &marker); err != nil || marker.Profile != defaultsMarkerProfile || marker.Applied == nil {
		return defaultsMarker{}, invalid
	}
	// Compare the values independently of JSON formatting or field order.
	// A typed decode must retain every field, including the fields in each
	// receipt, before a marker writer is allowed to merge anything into it.
	encoded, err := json.Marshal(marker)
	if err != nil {
		return defaultsMarker{}, invalid
	}
	var original, roundTrip any
	if json.Unmarshal(data, &original) != nil || json.Unmarshal(encoded, &roundTrip) != nil || !reflect.DeepEqual(original, roundTrip) {
		return defaultsMarker{}, invalid
	}
	if !validMarkerRecords(marker) {
		return defaultsMarker{}, invalid
	}
	return marker, nil
}

func validMarkerReceipt(rule appliedRule) bool {
	return len(rule.Program) <= 4096 &&
		(identity.ValidSubjectProgram(rule.Program) || remote.ValidSubjectProgram(rule.Program) ||
			identity.ValidBoxSubject(rule.Program) || identity.ValidPublisherSubject(rule.Program)) &&
		rights.ValidDecisionQuery(rule.Action, rule.Resource)
}

func validMarkerRecords(marker defaultsMarker) bool {
	applied := make(map[appliedRule]bool, len(marker.Applied))
	for _, rule := range marker.Applied {
		if applied[rule] || rule != automaticPermissionAdoption && !validMarkerReceipt(rule) {
			return false
		}
		applied[rule] = true
	}
	providers := make(map[appliedRule]bool, len(marker.ProviderConfig))
	for _, rule := range marker.ProviderConfig {
		if providers[rule] || !validMarkerReceipt(rule) {
			return false
		}
		providers[rule] = true
	}
	removed := make(map[appliedRule]bool, len(marker.ConfigRemoved))
	for _, row := range marker.ConfigRemoved {
		if removed[row.Rule] || !validMarkerReceipt(row.Rule) || row.Revision == "" {
			return false
		}
		removed[row.Rule] = true
	}
	return true
}

// writeMarkerContext adds the rules marker records to the marker file. The marker
// only grows: it merges with the file as it is under the file's lock, so a
// concurrent installation (the runtime's own, installFor for a declared
// provider, or a second runtime on the same state) never drops a rule another
// one recorded, and a rule the person revoked is never written again.
func (r *runtimeRights) writeMarkerContext(ctx context.Context, marker defaultsMarker) error {
	if r.policyOutage {
		return rights.ErrDecisionStateMissing
	}
	return cas.ChangeLimitContext(ctx, r.marker, maxDefaultsMarker, func(cur []byte) ([]byte, error) {
		if cur == nil {
			return nil, errors.New("rights: automatic permission marker is missing")
		}
		current, err := r.decodeMarker(cur)
		if err != nil {
			return nil, err
		}
		merged := map[appliedRule]bool{}
		received := current.Applied
		for _, a := range received {
			merged[a] = true
		}
		for _, a := range marker.Applied {
			if merged[a] || containsPermissionReceipt(received, a) {
				continue
			}
			merged[a] = true
			received = append(received, a)
		}
		providers := current.ProviderConfig
		for _, a := range marker.ProviderConfig {
			if !slices.Contains(providers, a) {
				providers = append(providers, a)
			}
		}
		return markerBytesWithConfig(merged, current.ConfigRemoved, providers)
	})
}

func markerBytesWithConfig(applied map[appliedRule]bool, removed []configRemovedRule, providers []appliedRule) ([]byte, error) {
	data, err := markerBytes(applied)
	if err != nil || len(removed)+len(providers) == 0 {
		return data, err
	}
	var result defaultsMarker
	if err := json.Unmarshal(data, &result); err != nil {
		return nil, err
	}
	result.ConfigRemoved = removed
	result.ProviderConfig = providers
	return json.Marshal(result)
}

// startMarker reads the marker, creating it under its lock when absent. A
// policy file that exists while no marker does was made before the marker:
// the runtime then granted the operators the credentials rules when it
// created the file, and those count as received. The check and the creation
// share the marker's lock, and every installation creates the marker before
// it can create the policy file, so concurrent first installations on one
// state (two runtime starts) credit nothing that was never written.
func (r *runtimeRights) startMarker() (defaultsMarker, error) {
	if r.policyOutage {
		return defaultsMarker{}, rights.ErrDecisionStateMissing
	}
	var marker defaultsMarker
	var invalid error
	err := cas.ChangeLimit(r.marker, maxDefaultsMarker, func(cur []byte) ([]byte, error) {
		if cur != nil {
			current, err := r.decodeMarker(cur)
			if err != nil {
				invalid = err
				return nil, invalid
			}
			marker = current
			return cur, nil
		}
		if r.automaticReceipts.adoptionChecked.Load() {
			return nil, errors.New("rights: automatic permission marker is unavailable")
		}
		applied := map[appliedRule]bool{}
		if _, err := os.Stat(r.path); err == nil {
			for _, program := range r.operators {
				for _, action := range []string{credentials.ActionManage, credentials.ActionRead} {
					applied[appliedRule{program, action, credentials.ResourceAccount}] = true
				}
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("rights: %w", err)
		}
		data, err := markerBytes(applied)
		if err != nil {
			return nil, err
		}
		marker = defaultsMarker{Profile: defaultsMarkerProfile}
		for a := range applied {
			marker.Applied = append(marker.Applied, a)
		}
		return data, nil
	})
	if invalid != nil {
		return defaultsMarker{}, invalid
	}
	if err != nil {
		return defaultsMarker{}, fmt.Errorf("rights: %s: %w", defaultsMarkerFile, err)
	}
	return marker, nil
}

// invalidMarkerError is a marker file that exists but is not this profile's.
type invalidMarkerError struct{ path string }

func (e invalidMarkerError) Error() string {
	return fmt.Sprintf("rights: %s is not %s; no installation rule is written until it is repaired or removed", e.path, defaultsMarkerProfile)
}

// markerBytes is the marker file recording applied, in a stable order.
func markerBytes(applied map[appliedRule]bool) ([]byte, error) {
	next := defaultsMarker{Profile: defaultsMarkerProfile, Applied: make([]appliedRule, 0, len(applied))}
	for a := range applied {
		next.Applied = append(next.Applied, a)
	}
	slices.SortFunc(next.Applied, func(a, b appliedRule) int {
		return strings.Compare(a.Program+"\x00"+a.Action+"\x00"+a.Resource, b.Program+"\x00"+b.Action+"\x00"+b.Resource)
	})
	data, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

// gateByRights has each composed resource service decide its gated actions in
// the runtime's own process: config
// ReplaceUser, logging history reads and observation, model lookup per
// registry, router inventory and routes, and job Submit. Config reads, log
// writes and a caller's own work stay open. A nil decider makes each gated
// call unavailable: an absent policy is never permission.
func gateByRights(o *host.Options, decider host.Decider) {
	o.ConfigEditPolicy = host.ConfigEditPolicyFromRights(decider)
	o.LogHistoryPolicy = host.HistoryPolicyFromRights(decider)
	o.LogApplicationHistoryPolicy = host.ApplicationHistoryPolicyFromRights(decider)
	o.LogSourcePolicy = host.SourcePolicyFromRights(decider)
	if o.ModelRegistry != nil {
		o.ModelPolicy = host.ModelPolicyFromRights(decider)
	}
	if o.Router != nil {
		o.RouterPolicy = host.RouterPolicyFromRights(decider)
	}
	if o.ResourceTable != nil {
		o.ResourceTablePolicy = host.ResourceTablePolicyFromRights(decider)
	}
	if o.JobRoot != "" {
		o.JobMethodPolicy = host.JobPolicyFromRights(decider, host.JobRightsActions)
	}
}

// installationRules are the exact rules each operator program holds by
// installation for the capabilities this composition serves.
// Model lookup has one rule per
// composed registry.
func installationRules(o host.Options, registries []string) []installationRule {
	rules := []installationRule{
		{host.ConfigEditAction, host.ConfigEditResource},
		{host.LogHistoryAction, host.LogHistoryResource},
	}
	// Settings reads are a separate exact grant, not an implication of editing.
	if o.ConfigTyped.ReadPolicy != nil {
		for _, descriptor := range configwire.ConfigKeyDescriptors() {
			rules = append(rules, installationRule{host.ConfigKeyReadAction, descriptor.Key})
		}
	}
	if o.JobRoot != "" {
		for _, action := range []string{host.JobSubmitAction, host.JobCancelAction, host.JobInventoryAction} {
			rules = append(rules, installationRule{action, host.JobResource})
		}
		// The person's download operator, beside a composed download
		// executor: its read and its raise [DL-O1].
		if kind, ok := o.JobExecutor.(acceptanceprovider.KindOperatorServer); ok && kind.KindOperatorContract() == host.DownloadOperatorResource {
			rules = append(rules, installationRule{host.DownloadOperatorReadAction, host.DownloadOperatorResource},
				installationRule{host.DownloadScheduleRaiseAction, host.DownloadOperatorResource},
				installationRule{host.DownloadRestartAction, host.DownloadOperatorResource},
				installationRule{host.DownloadPartialDeleteAction, host.DownloadOperatorResource})
		}
	}
	for _, registry := range registries {
		rules = append(rules, installationRule{host.ModelLookupAction, registry})
	}
	if o.Router != nil {
		rules = append(rules, installationRule{routerservice.ActionInventory, routerservice.ResourceInventory}, installationRule{routerservice.ActionRoute, host.RoutesResource})
	}
	if o.RouterResidents != nil {
		// Free memory and Load, standing acts: every operator program but
		// the question presenter (presenterWithheld), on the service itself,
		// so the rule names no host and carries no host binding.
		rules = append(rules, installationRule{routerservice.ActionResidentLoad, routerservice.ResourceResidents},
			installationRule{routerservice.ActionResidentUnload, routerservice.ResourceResidents})
	}
	if o.StorageInventoryPolicy != nil {
		// Setup in the Panel finds a model this machine already holds
		// through the composed storage inventory, as the Models page reads
		// the router's inventory.
		rules = append(rules, installationRule{inventoryReadAction, storageservice.InventoryResource})
		// Setup and the Models and Storage pages read every record through
		// operator@1; bytes stay behind content.read per digest.
		rules = append(rules, installationRule{storageservice.OperatorReadAction, storageservice.OperatorResource})
	}
	if o.ResourceTable != nil {
		rules = append(rules, installationRule{host.ResourceTableReadAction, host.ResourceTableReadResource})
	}
	if o.ResourceLeases != nil {
		rules = append(rules, resourceRules()...)
	}
	if o.Credentials != nil {
		rules = append(rules, installationRule{credentials.ActionManage, credentials.ResourceAccount}, installationRule{credentials.ActionRead, credentials.ResourceAccount})
	}
	if o.Inference != nil {
		rules = append(rules, installationRule{inference.ActionHostManage, credentials.ResourceAccount}, installationRule{inference.ActionKeyIssue, credentials.ResourceAccount},
			installationRule{inference.ActionAuditRead, credentials.ResourceAccount}, installationRule{inference.ActionSelectionManage, credentials.ResourceAccount},
			installationRule{inference.ActionSelectionManageFor, credentials.ResourceAccount})
	}
	if o.Applications != nil {
		// Operators manage the directory. Reading and starting an entry
		// follows its registration: the Panel's confirmed Register writes
		// its own rules, and a self-registration has the runtime write them
		// (APPLICATIONS.md); installation names no app.
		rules = append(rules, installationRule{ActionApplicationManage, credentials.ResourceAccount})
	}
	if o.Registry != nil {
		rules = append(rules, installationRule{ActionProviderManage, credentials.ResourceAccount})
	}
	return rules
}

// configure publishes the decision point, its operator profile and every
// action the composed capabilities register.
func (r *runtimeRights) configure(o *host.Options, actions []string) error {
	return r.configureContext(context.Background(), o, actions)
}

// configureContext is configure within ctx's time: the policy's first
// order and state read end when ctx ends.
func (r *runtimeRights) configureContext(ctx context.Context, o *host.Options, actions []string) error {
	if r == nil {
		return nil
	}
	r.setup.Lock()
	defer r.setup.Unlock()
	if r.policyOutage {
		o.RightsPolicy, o.RightsEndpoint, o.RightsOperator = r.policy, r.endpoint, r.authorizeOperator
		o.RightsActions = nil
		return nil
	}
	// Freeze actual receiving presence once, before any composed host serves.
	// Known target grammar was loaded earlier, even when a receiver is absent.
	credentialReady := false
	if scoped, ok := o.Credentials.(interface{ ScopedAvailable() bool }); ok {
		credentialReady = scoped.ScopedAvailable()
	}
	logReady := false
	if provider, ok := o.Sink.(interface{ ApplicationHistoryAvailable() bool }); ok {
		logReady = provider.ApplicationHistoryAvailable() && o.LogApplicationHistoryPolicy.Check != nil && o.LogApplicationHistoryPolicy.Fits != nil
	}
	catalog, err := grants.SelectorPermissionDefinitions(grants.SelectorServices{Credentials: credentialReady, ApplicationLogs: logReady})
	if err != nil {
		if r.adoptionInitialize {
			return err
		}
		if o.OnError != nil {
			o.OnError(err)
		}
		return nil
	}
	r.policy.Definitions = catalog
	// Revision initialization can create the policy file. Establish the existing
	// installation marker first, while absence still distinguishes a fresh state
	// from a genuine policy predating the marker.
	_, markerErr := r.startMarker()
	if !r.mayRegisterActions(markerErr) {
		if r.adoptionInitialize {
			return markerErr
		}
		if o.OnError != nil {
			o.OnError(markerErr)
		}
		return nil
	}
	// This owner versions native defaultExcluded semantics. Bump on a semantic change.
	// A bump changes the observation only; it never refuses a stored minimum.
	var refused []string
	o.RightsActions, refused = r.policy.ConfigureInstallationActions(append(o.RightsActions, actions...))
	for _, action := range refused {
		slog.Warn("rights: installation action could not be reserved", "action", action)
	}
	err = r.policy.EnableRevisionDecisionsContext(ctx, rightsRevisionLabel(r.policy.BoxOwnApplications()))
	if r.adoptionInitialize {
		if err != nil {
			return fmt.Errorf("rights: initialize the new policy: %w", err)
		}
		r.policy.StateRequired = true
		if err := r.policy.CheckState(ctx); err != nil {
			return fmt.Errorf("rights: read the new policy: %w", err)
		}
		// The integrity record now shows the account has saved permissions,
		// before the person can set a Block. A failed save is written by the
		// policy watch's next check.
		if err := r.policy.CheckIntegrity(ctx); err != nil {
			slog.Warn("rights: the new policy's integrity record was not saved", "error", err)
		}
	} else if err != nil && o.OnError != nil {
		o.OnError(err)
	}
	o.RightsPolicy, o.RightsStatePath, o.RightsEndpoint, o.RightsOperator = r.policy, r.path, r.endpoint, r.authorizeOperator
	return nil
}

// These receiving paths are always quiet and preserve the shared owner snapshot.
// Captured targets come from the receiving capability and are never re-prepared.
func (r *runtimeRights) CheckBatchContext(ctx context.Context, subject rwire.Subject, request rwire.CheckBatchRequest) rwire.BatchDecision {
	if r == nil || r.policy == nil {
		return rwire.BatchDecision{Outcome: rwire.BatchCheckOutcomeUnavailable, Outcomes: []rwire.DecisionOutcome{}}
	}
	if subject.Account != r.owner {
		return rwire.BatchDecision{Outcome: rwire.BatchCheckOutcomeForbidden, Outcomes: []rwire.DecisionOutcome{}}
	}
	ctx, cancel := decisionStep(ctx)
	defer cancel()
	ctx, note := r.bindCaller(ctx, subject)
	decision := r.policy.CheckBatchContext(ctx, subject, request)
	if decision.Outcome == rwire.BatchCheckOutcomeChecked && len(request.Resources) > 0 && slices.Contains(decision.Outcomes, rwire.DecisionOutcomePermitted) {
		r.admitted(note, true, subject, request.Resources[0].Permission.Action, "typed")
	}
	return decision
}
func (r *runtimeRights) CheckLegacyOperationContext(ctx context.Context, subject rwire.Subject, request rwire.LegacyOperationRequest) rwire.Decision {
	if r == nil || r.policy == nil {
		return rwire.Decision{Outcome: rwire.DecisionOutcomeUnavailable}
	}
	if subject.Account != r.owner {
		return rwire.Decision{Outcome: rwire.DecisionOutcomeForbidden}
	}
	ctx, cancel := decisionStep(ctx)
	defer cancel()
	ctx, note := r.bindCaller(ctx, subject)
	decision := r.servingStanding(ctx, subject, request.LegacyAction, request.LegacyResource, r.policy.CheckLegacyOperationContext(ctx, subject, request))
	r.admitted(note, decision.Outcome == rwire.DecisionOutcomePermitted, subject, request.LegacyAction, request.LegacyResource)
	return decision
}

// rightsRevisionLabel versions this owner's native callback semantics and
// the box applications its box-own proofs check, in order
// (RULING-2026-12-05-big-batch 1.1, batch-2 7(c)). Bump the version on a
// semantic change.
func rightsRevisionLabel(boxOwnApps []string) string {
	label := "openabstractions.user-runtime.rights/v1"
	if len(boxOwnApps) != 0 {
		label += " box-own:" + strings.Join(boxOwnApps, ",")
	}
	return label
}

// unsignedImageStanding is rights' standing of an unsigned image at a path,
// refused while the policy is unavailable.
func (r *runtimeRights) unsignedImageStanding(ctx context.Context, s rwire.Subject, digest string, size int64) rights.ImageStanding {
	if r == nil || r.policy == nil {
		return rights.ImageStanding{Outcome: rights.ImageRefused}
	}
	ev := identity.ImageEvidence{Program: s.Program, Proof: identity.ProofUnsigned, SHA256: digest, Size: size}
	return r.policy.ImageStanding(ctx, ev, r.policy.PinOf(ctx, s))
}

// imageStanding is rights' standing of an image against a pin, refused
// while the policy is unavailable.
func (r *runtimeRights) imageStanding(ctx context.Context, ev identity.ImageEvidence, pin rights.ImagePin) rights.ImageStanding {
	if r == nil || r.policy == nil {
		return rights.ImageStanding{Outcome: rights.ImageRefused}
	}
	return r.policy.ImageStanding(ctx, ev, pin)
}

// peerImageStanding is rights' standing of the image peer runs, refused
// while the policy is unavailable.
func (r *runtimeRights) peerImageStanding(ctx context.Context, peer *identity.Peer) rights.ImageStanding {
	if r == nil || r.policy == nil {
		return rights.ImageStanding{Outcome: rights.ImageRefused}
	}
	ev, subject, ok := r.policy.PeerImageEvidence(ctx, peer)
	if !ok {
		return rights.ImageStanding{Outcome: rights.ImageRefused}
	}
	return r.policy.ImageStanding(ctx, ev, r.policy.PinOf(ctx, subject))
}
