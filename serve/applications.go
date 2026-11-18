package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	rawcas "github.com/openabstractions/abstraction-cas/go"
	cas "github.com/openabstractions/abstraction-cas/go/api"
	appservice "github.com/openabstractions/abstraction-facade/go/service/applications"
	watch "github.com/openabstractions/abstraction-watch/go"
	"log"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	asks "github.com/openabstractions/abstraction-asks/go"
	identity "github.com/openabstractions/abstraction-identity"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	rightspolicy "github.com/openabstractions/abstraction-rights/go"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

const (
	ActionApplicationManage   = "abstraction.facade/application.manage"
	ActionApplicationRead     = "abstraction.facade/application.read"
	ActionApplicationAnnounce = "abstraction.facade/application.announce"
	ActionApplicationActivate = "abstraction.facade/application.activate"
	ActionApplicationMessage  = "abstraction.facade/application.message"
	// ActionApplicationRegisterSelf is Register of the caller's own program,
	// decided on account (rights.ActionApplicationRegisterSelf).
	ActionApplicationRegisterSelf = "abstraction.facade/application.register_self"
	ApplicationsContract          = "abstraction.facade/applications@2"
)

type applicationLease struct {
	application    string
	owner          rights.Subject
	session        string
	value          wire.ApplicationInstance
	deadline       time.Time
	agentAdmission *applicationAgentAdmission
	// process is the announcing process, when the runtime knows it. A
	// process's re-admission retires its own older instance of the same key
	// (ruling 2026-11-26, 6).
	process    identity.Process
	hasProcess bool
	// Announcer owns the occurrence across timed renewals. Applications@3
	// records it without opting into the legacy inbox's deduplication.
	announcer *identity.Process
	leaseSpan time.Duration
	hold      *applicationPresenceHold
	// heldRenewal marks a lease whose last renewal was a Hold's timed
	// answer to the announcing process. An Announce replaces the lease and
	// clears it.
	heldRenewal bool
}

// sameInstanceKey reports an instance of the same process, session,
// application and context names (ruling 2026-11-26, 6). Another process's
// instance never matches.
func (l applicationLease) sameInstanceKey(o applicationLease) bool {
	if !l.hasProcess || !o.hasProcess || !sameInboxProcess(l.process, o.process) || l.application != o.application || l.session != o.session ||
		l.owner.Account != o.owner.Account || !samePrograms(l.owner.Program, o.owner.Program) || len(l.value.Contexts) != len(o.value.Contexts) {
		return false
	}
	for i := range l.value.Contexts {
		if l.value.Contexts[i].Name != o.value.Contexts[i].Name {
			return false
		}
	}
	return true
}

// instanceOpenedLocked reports an instance that holds a native inbox row.
func (d *applicationDirectory) instanceOpenedLocked(id string) bool {
	if d.nativeInboxes == nil {
		return false
	}
	for _, row := range d.nativeInboxes.rows {
		if row.instance == id {
			return true
		}
	}
	return false
}

// retireOwnInstanceLocked removes older's lease when newer is the same
// process's re-admission under the same key and older holds no inbox row any
// more. Its contexts are live under newer: no presence end and no lapse line.
func (d *applicationDirectory) retireOwnInstanceLocked(older, newer string) {
	o, ok := d.instances[older]
	n, live := d.instances[newer]
	if older == newer || !ok || !live || !o.sameInstanceKey(n) || d.instanceOpenedLocked(older) {
		return
	}
	d.removeInstanceLocked(older)
}

type applicationActivationAttempt struct {
	done       chan struct{}
	result     wire.ApplicationActivationResult
	completed  bool
	generation uint64
	session    string
	// readinessMs is the recipe's readiness budget. A retained terminal
	// attempt expires at expires, set from it when the attempt completes; a
	// zero expires never expires.
	readinessMs int64
	expires     time.Time
}

// A start that missed readiness keeps its terminal attempt so a request in
// the meantime cannot launch a duplicate process. The attempt lasts twice the
// readiness budget, at least activationRetentionFloor and at most
// activationRetentionCeiling. The next activate after that starts afresh.
const (
	activationRetentionFloor   = 30 * time.Second
	activationRetentionCeiling = 2 * time.Minute
)

func activationRetention(readinessMs int64) time.Duration {
	return min(max(2*time.Duration(readinessMs)*time.Millisecond, activationRetentionFloor), activationRetentionCeiling)
}

// expireAttemptsLocked drops retained terminal attempts past their retention.
// A dropped tombstone of a removed descriptor also drops its generation.
func (d *applicationDirectory) expireAttemptsLocked() {
	now := d.now()
	for name, attempt := range d.attempts {
		if !attempt.completed || attempt.expires.IsZero() || now.Before(attempt.expires) {
			continue
		}
		delete(d.attempts, name)
		if attempt.generation == d.generations[name] {
			continue
		}
		if _, ok := d.descriptors[name]; ok {
			continue
		}
		if d.v3 != nil {
			if _, ok := d.v3.entries[name]; ok {
				continue
			}
		}
		delete(d.generations, name)
	}
}

type applicationDirectory struct {
	// partyRefresh is the messaging facts preparation in flight, shared by
	// every caller that asks for it meanwhile (refreshMessagePartyFacts).
	partyRefreshMu sync.Mutex
	partyRefresh   *messagePartyRefresh
	// partyPrepared counts messaging facts preparations.
	partyPrepared atomic.Int64
	// imageStanding is rights' standing of an image against a pin.
	imageStanding func(context.Context, identity.ImageEvidence, rightspolicy.ImagePin) rightspolicy.ImageStanding
	// ownedApplicationSet holds the variables an application this runtime
	// starts receives (applicationEnvironment); nil names none.
	ownedApplicationSet     atomic.Pointer[[]string]
	hostBindingOwner        atomic.Pointer[runtimeProviders]
	localEngineHosts        applicationLocalHosts
	localEngineHostsChanged func()
	messageRecheck          *watch.Recheck        // guarded by mu
	messageProgressChanged  func(receiver string) // guarded by mu
	presenceDeadlineChanged chan struct{}
	mu                      sync.RWMutex
	dir, epoch              string
	messageLoopCursorKey    string
	base                    cas.Value
	store                   cas.BoundedFileStore
	owner                   string
	descriptors             map[string]wire.ApplicationDescriptor
	v3                      *applicationV3Registrations
	offerPageKey            [32]byte                    // authenticates Panel offer continuations for this open
	offerViewChanged        chan struct{}               // obsolete Registry offers observation; guarded by mu
	offerPlans              map[string]modelOfferPlan   // private Panel plans; guarded by mu
	offerClaims             map[string]*modelOfferClaim // provisional and settled consumption; guarded by mu
	programsChanged         func()
	inventoryRegistryMu     sync.Mutex
	inventoryRegistryEpoch  chan struct{}
	// wakeProgramObservers is the checked form of programsChanged used by
	// the grouped Keep owner after re-reading its exact committed receipt.
	wakeProgramObservers func() error
	programKeepImage     func(context.Context, applicationV3Source) (activationImageHold, error)
	// The config catalogue owns key meaning; nil admits no declared config key.
	programConfigKeyKnown  func(string) bool
	programConfigKeep      func(context.Context, string, []string) error
	programConfigRemove    func(context.Context, string) error
	programConfigReconcile func(context.Context, map[appliedRule]bool, func() error) error
	programConfigReport    func(error)
	// providerConfigSettle reconciles grants after an attempt. The runtime
	// starts this worker before serving a directory with Config enabled.
	providerConfigSettle *watch.Recheck
	// programHoldKeep, when set, writes the hold rules a kept integration's
	// program gets (registry_v3_keep_hold.go).
	programHoldKeep func(program string) error
	// programHoldReceipt adopts the receipt a prior Keep already recorded.
	programHoldReceipt func(context.Context, string)
	// programHoldGrant uses the exact registration a new Keep authorized.
	programHoldGrant func(context.Context, string, func() error) error
	// setupChatGrant writes the setup chat rule for a requester the person
	// answered Set up for (setup_request_chat.go).
	setupChatGrant func(context.Context, rights.Subject, func() error) error
	// programHoldRetire, when set, removes the hold rules written for
	// programs that are no longer a kept integration.
	programHoldRetire    func(ctx context.Context, kept []string) error
	programConfigManaged func(context.Context, *identity.Peer, providerConfigRegistration) error
	// roleDecode is the native manifest owner's pure declaration projection.
	roleDecode func([]byte, string) (bool, error)
	roles      atomic.Pointer[applicationRoles]
	// agentClass is the last messaging facts prepared or published. The
	// agent-messages default reads it while a registration write has
	// cleared roles; only the next successful preparation replaces it.
	agentClass           atomic.Pointer[messagePartyFacts]
	messageRegistrations [4]*messageRegistrationSnapshot // guarded by mu
	// v3Changed closes mediation ownership for an obsolete revision, outside
	// storage callbacks and the directory lock. It never owns GUI/job lifetime.
	v3Changed func(name, revision string)
	// integrationUpdateWaits holds, per integration name, the end of a
	// running Windows Installer transaction that keeps the registration.
	// integrationRecheck asks discovery for another pass when it ends.
	integrationUpdateWaitsMu sync.Mutex
	// imageContinues replaces the Rights check of a changed enrolled image in
	// tests, whose folders are never administrator-only.
	imageContinues         func(ctx context.Context, subject rights.Subject, name, key, digest string) (bool, error)
	integrationUpdateWaits map[string]<-chan error
	integrationRecheck     func()
	// unconfirmed holds the entries their own program registered under the
	// registration default and the person has not kept, each with the
	// question asked for that registration and the publisher bound from it,
	// kept in self-registered.json beside descriptors.json; selfBase is that
	// file's last read or written value.
	unconfirmed map[string]selfMark
	selfBase    cas.Value
	// pins holds each applications@2 entry's continuity owner, its signer or
	// unsigned image pin, kept in application-pins.json; pinsBase is that
	// file's last read or written value (application_legacy_pins.go).
	pins     map[string]applicationLegacyPin
	pinsBase cas.Value
	// legacyPin, when set, replaces applicationLegacyImagePin, the read of a
	// registered program's signer or image pin.
	legacyPin   func(context.Context, string) (applicationLegacyPin, error)
	instances   map[string]applicationLease
	attempts    map[string]*applicationActivationAttempt
	generations map[string]uint64
	changed     chan struct{}
	gate        *watch.Gate
	now         func() time.Time
	decide      func(context.Context, rights.Subject, string, string) (bool, error)
	// registeredSelf, when set, runs after a program registered its own
	// descriptor, outside the directory lock: the runtime lets its operator
	// programs read and start the entry.
	registeredSelf func(name string)
	// receiveGrant checks the person's grant of a receiver name to the app
	// registering itself, asking on first registration, and reports a name
	// another app holds. Nil grants every name.
	receiveGrant func(ctx context.Context, s rights.Subject, publisher func() asks.Publisher, name string, code identity.Code, proof identity.Proof) (refusal string)
	// receiveAwait waits, by push, for the person's answer to the open
	// question, by id, for a program's receiver name. It reports true once the name
	// is permitted, and false on a Deny, an expiry, a withdrawn question or
	// the end of ctx. Nil holds no refused registration.
	receiveAwait func(ctx context.Context, s rights.Subject, question string) bool
	// takeOverName moves name, with every rule of its holder, to the
	// installed integration image to and returns the former holder's
	// program, or "" when nothing moved. Nil moves nothing.
	takeOverName func(ctx context.Context, name string, to rights.Subject) (string, error)
	// nameRefused reports a Never allow on a name's receive for an account.
	nameRefused func(ctx context.Context, name, account string) (bool, error)
	// receiveGrantAsked is receiveGrant that also returns the id of the
	// name question it left open, or "". Nil uses receiveGrant.
	receiveGrantAsked func(ctx context.Context, s rights.Subject, publisher func() asks.Publisher, name string, code identity.Code, proof identity.Proof) (refusal, question string)
	// heldPanelRegistered gives the Panel's read and activate rows for an
	// entry a held Panel registration created after the person's Allow.
	heldPanelRegistered func(ctx context.Context, caller rights.Subject, name string)
	// pendingLife bounds the held registrations' waits: the runtime's
	// lifetime. Nil holds none.
	pendingLife context.Context
	// pending holds, in memory, a program's own or an operator's registration refused
	// while its name waits for the person (application_v3_name_pending.go).
	pending pendingNames
	// registeredV3 runs after a held registration is applied, as the
	// applications@3 gateway runs after an applied Register.
	registeredV3 func(context.Context)
	// receiveReleased frees the receiver name of a removed registration:
	// its application.receive permit goes and the app's other rules stay.
	// It runs after the directory lock is released; nil frees nothing.
	receiveReleased func(ctx context.Context, name, program string)
	// v3Attached runs once the registrations are read, outside the lock.
	v3Attached func()
	// releasedNames are the names removed under the current lock, each
	// with the program its registration named.
	releasedNames []releasedReceiver
	// keepRetired holds the ids of the Keep questions an earlier version
	// asked about entries the open repaired; the runtime retires them once
	// its asks service starts (retireKeepQuestions).
	keepRetired []string
	// waitedAtOpen names the entries this start registered that an earlier
	// version left waiting for the person's Keep. The person never kept
	// them, and the receiver-name upgrade pass gives them no name.
	waitedAtOpen map[string]bool
	// askKeep, when set, has the runtime ask the person whether to keep the
	// self-registered entry name (runtime_self_registered.go).
	askKeep func(name string) error
	// askKeepForReview binds an unchanged native Review to its exact pending image.
	askKeepForReview func(context.Context, programReviewQuestion) error
	// reviewProgramReplacement hands the exact old and new PROGRAM revisions
	// to the grouped review owner after a conditional Replace has committed.
	reviewProgramReplacement func(key, previous, revision string, grouped bool) (bool, error)
	// requestGroupedProgramReview queues the grouped worker without waiting
	// when an exact Replace committed but could not return an applied result.
	requestGroupedProgramReview func()
	// groupedReplaceRevisions tracks the exact supported group revision under
	// the same lock that advances a conditional Replace.
	groupedReplaceRevisions map[string]string
	// connects holds the Panel's pending Connect clicks
	// (application_connect_expectation.go); connectPanel admits the Panel
	// program that records them, and connectPeer requires its live transport
	// identity before recording a click. keepConnected, when set, keeps a
	// waiting registration a Connect click matched; connectReport reports a
	// Connect record that could not be written.
	connects      connectExpectations
	connectPanel  func(program string) bool
	connectPeer   func(context.Context, *identity.Peer) bool
	keepConnected func(name, revision string) (string, bool)
	connectReport func(error)
	connectRules  *runtimeRights
	pendingEnds   *rightspolicy.DecisionPolicy
	// adminConnectApply writes the manifest's Connect rules for an app an
	// admin Connect entry kept (admin_connect.go).
	adminConnectApply    func(ctx context.Context, name, revision, program string)
	forgetUpgradeConnect func(context.Context, string) error
	// catalogueHostHold reopens the installed host held by an agent Keep.
	// Tests substitute only the platform image proof.
	catalogueHostHold func(context.Context, catalogueHostRecord) (*heldApplicationManifest, error)
	// activity, when set, writes one Activity line to the runtime's log.
	// startAttempt, when set, observes name starting: person is a start
	// the person made through OpenAbstractions, and false is a program
	// announcing its own start. Only tests set it.
	startAttempt func(name string, person bool)
	activity     func(event, msg string, attrs map[string]string)
	// removalsAnnounced holds the revisions of the removal records whose
	// refusal already wrote its Activity line since this runtime started.
	// The directory lock guards it.
	removalsAnnounced map[string]bool
	// imagePin, when set, replaces applicationHeldPin, the full read of a
	// held image's SHA-256 and size.
	imagePin func(context.Context, *heldApplicationManifest) (string, int64, error)
	launch   func(string, []string) error
	// starts is the start log, oldest first, startsSince its eviction time
	// and startsBase starts.json's last read or written value
	// (application_starts.go); operator admits ListStarts' callers.
	starts         []wire.ApplicationStart
	startsSince    int64
	startsBase     cas.Value
	operator       func(program string) bool
	agentQuestions *agentEnrollmentQuestions
	agentImage     func(context.Context, string, string) (applicationAgentImage, error)
	agentExcluded  func(context.Context, string, string) (bool, error)
	// installMove is the runtime's install-move rule (install_move.go), set at
	// start; nil when the runtime runs outside an OA tools folder.
	installMove atomic.Pointer[installMove]
	// agentMaintenance updates a kept connection under its first Keep
	// (ASK-R12): a same-source update that widens nothing commits with no
	// question, posts one notice with Undo and adds its Activity line
	// (architect popup ruling 2026-11-10, row 8). It is on for Windows; on
	// macOS the person's Update stays the consent in 0.8.0 (owner,
	// 2026-11-04). Tests set it independently.
	agentMaintenance bool
	// agentInstalledTrusted refuses an installed tools copy that a principal
	// other than SYSTEM, Administrators or TrustedInstaller could change;
	// nil uses trustedpath.CheckFile. Tests set it.
	agentInstalledTrusted  func(program string) error
	agentPublishedSource   func(context.Context) (agentUpdateImage, error)
	agentCompanionProducer agentCompanionProducer
	// agentStamp reads an image's cheap stamp; nil uses the platform owner.
	// agentImages retains verifications admission reuses while it is unchanged.
	agentStamp  func(string) (applicationAgentStamp, error)
	agentImages applicationAgentImages
	// admissions retains allowing agent admissions per process occurrence
	// (application_agent_admission_memo.go); inboxEnrollment is the native
	// inbox book's enrollment recheck, nil before the first inbox opens.
	admissions      agentAdmissions
	inboxEnrollment atomic.Pointer[watch.Recheck]
	// Set only by the batch owner while holding mu and the registration CAS.
	agentUpdateEdits   map[string]bool
	agentUpdateRetired []applicationAgentUpdate
	// messageBlock retires old-target questions and invalidates only the private
	// message permission while a durable registration reservation is held.
	messageBlock        func(context.Context, string) error
	nativeInboxes       *nativeInboxBook
	nativeInboxesClosed bool
	// The Windows runtime's private boxed helper receipts. Ordinary native
	// inbox callers continue through their existing admission.
	boxChatClaim atomic.Pointer[boxChatClaimFunc]
	// nativeInboxesEnd ends once the native inboxes close; message waits end
	// with it.
	nativeInboxesEnd nativeInboxesEnd
	// Only trusted runtime composition supplies bounded native profile receiving.
	messageStartProfile func(context.Context, wire.ApplicationDescriptor) (applicationMessageStartRequest, error)
	// messageStartChatsOnly limits starts to existing retained chats: a
	// question never starts a new session, the recipe's own included.
	messageStartChatsOnly bool
	// messageCodexRunning reports whether the person's Codex app runs. A
	// retained Codex chat is woken only through that app's queue; nil or an
	// error counts as closed.
	messageCodexRunning   func(context.Context) (bool, error)
	activationConfigFault func(string) error // private source-fixture interruption seam
	launchMessageStart    func(context.Context, applicationMessageStartRequest, func(context.Context) error) error
	messageStartOwned     *ownedMessageStarts
	// messageWakes holds each running woken turn's origin chain by its
	// application and inbox context, for the messages it sends.
	messageWakes messageWakes
	// integrationWakes holds each integration's last wake decision.
	integrationWakes integrationWakeStates
	// messageStartSession names the person's desktop session a start runs
	// in; nil reads this process's native session.
	messageStartSession func() (string, error)

	// presenceEnds keeps each receiver context's most recent presence end,
	// so a permitted sender learns why no inbox is live. presenceLapsed
	// records a lapse under the receiver's subject, outside the lock.
	presenceEnds   map[string]applicationPresenceEnd
	presenceLapsed func(program, application, contextName string, at time.Time)

	// messageAttachSessions lists an agent's existing sessions as attach
	// contexts. Nil keeps attach closed, like the production start resolver.
	messageAttachSessions func(context.Context, string) ([]applicationAttachSession, error)
	// messageAttachRefresh refreshes that listing once, for a Send to a
	// conversation missing from it.
	messageAttachRefresh func(context.Context, string) []applicationAttachSession
	// messageAttachWarm starts every named agent's refresh and waits once.
	messageAttachWarm func(context.Context, []string) bool
	// messageAttachCurrent reads an agent's snapshot without waiting.
	messageAttachCurrent func(string) []applicationAttachSession

	// setAside reports the records this directory and its registrations
	// set aside (records_set_aside.go).
	setAside setAsideNotes
}

func applicationToken() (string, error) {
	var raw [24]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}

func openApplications(state, owner string, decide func(context.Context, rights.Subject, string, string) (bool, error)) (*applicationDirectory, error) {
	if state == "" || owner == "" || decide == nil {
		return nil, errors.New("applications: state, owner and policy required")
	}
	epoch, err := applicationToken()
	if err != nil {
		return nil, err
	}
	d := &applicationDirectory{dir: filepath.Join(state, "applications"), owner: owner, epoch: epoch,
		messageLoopCursorKey:    rand.Text(),
		presenceDeadlineChanged: make(chan struct{}, 1),
		descriptors:             map[string]wire.ApplicationDescriptor{}, instances: map[string]applicationLease{}, attempts: map[string]*applicationActivationAttempt{}, generations: map[string]uint64{}, changed: make(chan struct{}), gate: watch.NewGate(watch.DefaultWaiters), now: time.Now, decide: decide, launch: launchApplication,
		agentMaintenance: runtime.GOOS == "windows"}
	if _, err := rand.Read(d.offerPageKey[:]); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(d.dir, 0700); err != nil {
		return nil, err
	}
	d.store = cas.BoundedFileStore{MaxBytes: 600 * 1024}
	d.base, err = d.store.Read(filepath.Join(d.dir, "descriptors.json"))
	if err != nil {
		return nil, err
	}
	// An unreadable descriptor is set aside and the others serve; a
	// set-aside descriptor this version reads comes back
	// (applications_set_aside.go).
	if err := d.repairDescriptorsAtOpen(); err != nil {
		return nil, err
	}
	if err := d.loadLegacyPins(); err != nil {
		return nil, err
	}
	d.unconfirmed = map[string]selfMark{}
	d.selfBase, err = d.store.Read(filepath.Join(d.dir, selfRegisteredFile))
	if err != nil {
		return nil, err
	}
	if d.selfBase.Data != nil {
		if decodeApplicationSelfMarks(d.selfBase.Data, &d.unconfirmed) != nil || d.unconfirmed == nil || len(d.unconfirmed) > 64 {
			return nil, errors.New("applications: invalid self-registered entries")
		}
		for name, mark := range d.unconfirmed {
			if !providerName.MatchString(name) || !mark.valid() || mark.Kind == "agent" && mark.Agent.Account != d.owner {
				return nil, errors.New("applications: invalid self-registered entry")
			}
		}
	}
	// An entry an earlier version left unconfirmed is registered: its mark
	// goes, its rules stay, and its open question is retired when the asks
	// service starts (retireKeepQuestions). A Remove in progress keeps its
	// mark and finishes.
	migrated := maps.Clone(d.unconfirmed)
	for name, mark := range migrated {
		if mark.genericPending() && !mark.Removing {
			for _, question := range []string{mark.Question, mark.UnboundQuestion} {
				if question != "" {
					d.keepRetired = append(d.keepRetired, question)
				}
			}
			delete(migrated, name)
			d.noteWaitedAtOpen(name)
		}
	}
	if len(migrated) != len(d.unconfirmed) {
		if err := d.persistUnconfirmedLocked(context.Background(), migrated); err != nil {
			return nil, err
		}
		log.Printf("applications: registered %d entries that waited for a Keep before 0.9.1", len(d.unconfirmed)-len(migrated))
	}
	// Setup's Keep records of earlier versions name nothing now.
	_ = os.Remove(filepath.Join(d.dir, "setup-kept.json"))
	d.seedEnrollmentPlacesAtOpen()
	d.loadStarts()
	if err := d.initializeMessageStarts(); err != nil {
		return nil, err
	}
	return d, nil
}

// selfRegisteredFile holds the unconfirmed self-registered entries.
const selfRegisteredFile = "self-registered.json"

// selfMark is one unconfirmed self-registered entry: the id of the question
// the runtime admitted for this registration, empty until one is admitted,
// and the program and publisher bound from the registering connection, which
// every question about this registration shows. Program is the path the
// platform proved for the caller, which may be spelled otherwise than the
// descriptor's program (a junction, a short name).
type selfMark struct {
	Kind                 string                `json:"kind,omitempty"`
	Agent                *applicationAgentMark `json:"agent,omitempty"`
	V3Revision           string                `json:"-"`
	RegistrationRevision string                `json:"registration_revision,omitempty"`
	// An older writer supplied no generation binding. Its occurrence remains
	// historical; only a fresh existing Keep/Remove question may act now.
	UnboundQuestion string `json:"unbound_question,omitempty"`
	Removing        bool   `json:"removing,omitempty"`
	RemovalRevision string `json:"removal_revision,omitempty"`
	Question        string `json:"question,omitempty"`
	Program         string `json:"program,omitempty"`
	ProgramKey      string `json:"program_key,omitempty"`
	Publisher       string `json:"publisher,omitempty"`
	Trusted         bool   `json:"trusted,omitempty"`
	Description     string `json:"description,omitempty"`
	OriginalName    string `json:"original_name,omitempty"`
}

func (m selfMark) registrationRevision() string {
	if m.V3Revision != "" {
		return m.V3Revision
	}
	return m.RegistrationRevision
}

func newSelfMark(program string, p asks.Publisher) selfMark {
	return selfMark{Program: program, Publisher: p.Subject, Trusted: p.Trusted, Description: p.Description, OriginalName: p.OriginalName}
}

func (m selfMark) publisher() asks.Publisher {
	return asks.Publisher{Subject: m.Publisher, Trusted: m.Trusted, Description: m.Description, OriginalName: m.OriginalName}
}

// boundProgram is the program the question names: the caller's bound
// program, or the descriptor's for a mark written without one.
func (m selfMark) boundProgram(v wire.ApplicationDescriptor) string {
	if m.Program != "" {
		return m.Program
	}
	return v.Program
}

func (m selfMark) valid() bool {
	if m.Kind != "" || m.Agent != nil {
		return m.Kind == "agent" && m.Agent != nil && m.validAgent()
	}
	if m.RegistrationRevision != "" {
		if len(m.RegistrationRevision) != 48 {
			return false
		}
		if _, err := hex.DecodeString(m.RegistrationRevision); err != nil {
			return false
		}
	}
	if m.Removing {
		if m.Question == "" || m.RegistrationRevision == "" || len(m.RemovalRevision) != 64 {
			return false
		}
		if _, err := hex.DecodeString(m.RemovalRevision); err != nil {
			return false
		}
	} else if m.RemovalRevision != "" {
		return false
	}
	for _, s := range []string{m.Question, m.UnboundQuestion, m.Publisher, m.Description, m.OriginalName} {
		if len(s) > 1024 || !utf8.ValidString(s) {
			return false
		}
	}
	return len(m.Program) <= 4096 && utf8.ValidString(m.Program) && len(m.ProgramKey) <= 1024 && utf8.ValidString(m.ProgramKey)
}

// persistUnconfirmedLocked writes next as the unconfirmed entries.
func (d *applicationDirectory) persistUnconfirmedLocked(ctx context.Context, next map[string]selfMark) error {
	return rawcas.ChangeLimitContext(ctx, filepath.Join(d.dir, "descriptors.json"), d.store.MaxBytes, func(current []byte) ([]byte, error) {
		legacy, err := decodeLegacyApplications(current)
		if err != nil {
			return nil, err
		}
		if err := d.persistUnconfirmedAtDescriptorLocked(ctx, next, legacy); err != nil {
			return nil, err
		}
		return current, nil
	})
}

func (d *applicationDirectory) persistUnconfirmedAtDescriptorLocked(ctx context.Context, next map[string]selfMark, legacy map[string]wire.ApplicationDescriptor) error {
	// A self-mark write can alter an agent admission (agentAdmissionChanged).
	defer d.agentAdmissionChanged()
	var retired []applicationAgentUpdate
	d.roles.Store(nil)
	if next == nil || len(next) > 64 {
		return errors.New("applications: invalid self registrations")
	}
	for _, m := range next {
		if !m.valid() || m.Kind == "agent" && m.Agent.Account != d.owner {
			return errors.New("applications: invalid self registration")
		}
	}
	raw, err := json.Marshal(next)
	if err != nil {
		return err
	}
	if err = d.narrowRegistrationEnrollments(ctx, next); err != nil {
		return err
	}
	if err = rawcas.ChangeLimitContext(ctx, filepath.Join(d.dir, selfRegisteredFile), d.store.MaxBytes, func(current []byte) ([]byte, error) {
		if (current == nil) != (d.selfBase.Data == nil) || !bytes.Equal(current, d.selfBase.Data) {
			return nil, rawcas.ErrMoved
		}
		marks := map[string]selfMark{}
		if current != nil && decodeApplicationSelfMarks(current, &marks) != nil || marks == nil {
			return nil, errors.New("applications: invalid self registrations")
		}
		if err := d.guardAgentUpdateMarks(marks, next); err != nil {
			return nil, err
		}
		remaining := agentUpdateIndex(next)
		for id, u := range agentUpdateIndex(marks) {
			if !u.Committed && u.Question != "" && remaining[id] == nil {
				retired = append(retired, *u)
			}
		}
		// Reservation retirement above belongs to this exact metadata mutation.
		raw, err = json.Marshal(next)
		if err != nil {
			return nil, err
		}
		for name, mark := range marks {
			if mark.Removing {
				if _, active := legacy[name]; active {
					if replacement, ok := next[name]; !ok || replacement != mark {
						return nil, errors.New("applications: Remove intent reserved")
					}
				}
			}
		}
		return raw, nil
	}); err != nil {
		return err
	}
	d.selfBase = cas.Value{Data: raw}
	d.unconfirmed = next
	d.agentUpdateRetired = append(d.agentUpdateRetired, retired...)
	d.writeRegistrationEnrollments(ctx, next)
	return nil
}

// setMarkLocked records name as unconfirmed with mark.
func (d *applicationDirectory) setMarkLocked(ctx context.Context, name string, mark selfMark) error {
	if mark.RegistrationRevision == "" {
		revision, err := applicationToken()
		if err != nil {
			return err
		}
		mark.RegistrationRevision = revision
	}
	if old, ok := d.unconfirmed[name]; ok && old == mark {
		return nil
	}
	next := maps.Clone(d.unconfirmed)
	next[name] = mark
	return d.persistUnconfirmedLocked(ctx, next)
}

// clearMarkLocked records name as confirmed, writing only on a change.
func (d *applicationDirectory) clearMarkLocked(ctx context.Context, name string) error {
	if _, ok := d.unconfirmed[name]; !ok {
		return nil
	}
	next := maps.Clone(d.unconfirmed)
	delete(next, name)
	return d.persistUnconfirmedLocked(ctx, next)
}

// unconfirmedOfLocked names the unconfirmed entries the program registered.
func (d *applicationDirectory) unconfirmedOfLocked(program string) []string {
	var names []string
	for name := range d.unconfirmed {
		if !d.unconfirmed[name].pendingOwnership() {
			continue
		}
		if v, ok := d.descriptors[name]; ok && samePrograms(v.Program, program) {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

func applicationEncodedFits(v any, limit int) bool {
	raw, err := json.Marshal(v)
	return err == nil && len(raw) <= limit
}

// validApplicationDescriptor is the Facade's one manifest check, which the
// Panel also applies before it shows a manifest for confirmation.
func validApplicationDescriptor(v wire.ApplicationDescriptor) bool {
	return appservice.ValidApplicationDescriptor(v) == nil
}

func validApplicationInterface(v wire.ApplicationInterface) bool {
	return providerName.MatchString(v.Name) && len(v.Protocol) > 0 && len(v.Protocol) <= 128 && len(v.Contract) <= 256
}

func (d *applicationDirectory) authorized(ctx context.Context, s rights.Subject, action, resource string) wire.ApplicationOutcome {
	if ctx.Err() != nil {
		return wire.ApplicationOutcomeUnavailable
	}
	if s.Account != d.owner || s.Program == "" {
		return wire.ApplicationOutcomeForbidden
	}
	// application.manage administers every app: registering, removing and
	// confirming others, agent enrollment and connect expectations. A box is
	// never an actor (rights RIGHTS-B1, box admission ruling §3 condition 2)
	// and is refused it whatever its rules name.
	if action == ActionApplicationManage && identity.ValidOneBoxSubject(s.Program) {
		return wire.ApplicationOutcomeForbidden
	}
	ok, err := d.decide(ctx, s, action, resource)
	if err != nil || ctx.Err() != nil {
		return wire.ApplicationOutcomeUnavailable
	}
	if !ok {
		return wire.ApplicationOutcomeForbidden
	}
	return wire.ApplicationOutcomeApplied
}

// lock permits a caller to leave while a durable mutation owns the directory.
// A contended caller waits in the mutex queue through one helper goroutine,
// which hands the lock over or, after the caller left, releases it at once.
func (d *applicationDirectory) lock(ctx context.Context) bool {
	if ctx.Err() != nil {
		return false
	}
	if !d.mu.TryLock() {
		acquired, left := make(chan struct{}), make(chan struct{})
		go func() {
			d.mu.Lock()
			select {
			case acquired <- struct{}{}:
			case <-left:
				d.releaseDirectoryLock()
			}
		}()
		select {
		case <-acquired:
		case <-ctx.Done():
			close(left)
			return false
		}
	}
	if ctx.Err() != nil {
		d.releaseDirectoryLock()
		return false
	}
	return true
}

// lockRead is for immutable directory admission. Writer cleanup remains
// with unlock; a reader never drains registrations or question retirements.
func (d *applicationDirectory) lockRead(ctx context.Context) bool {
	if ctx.Err() != nil {
		return false
	}
	if !d.mu.TryRLock() {
		acquired, left := make(chan struct{}), make(chan struct{})
		go func() {
			d.mu.RLock()
			select {
			case acquired <- struct{}{}:
			case <-left:
				d.mu.RUnlock()
			}
		}()
		select {
		case <-acquired:
		case <-ctx.Done():
			close(left)
			return false
		}
	}
	if ctx.Err() != nil {
		d.mu.RUnlock()
		return false
	}
	return true
}

// unlock owns successful-CAS question cleanup for directory mutations.
// Registration/storage callbacks have returned before their caller unlocks.
// Capture under the directory lock, then call Book after every mutation lock
// has released; retirement never reacquires this directory lock.
func (d *applicationDirectory) unlock() {
	d.unlockWithProviderFence(nil)
}

// A fenced registry edit must release its provider lock as well before
// retirement can enter the Book.
func (d *applicationDirectory) unlockWithProviderFence(release func()) {
	retired := d.agentUpdateRetired
	d.agentUpdateRetired = nil
	released, free := d.releasedNames, d.receiveReleased
	d.releasedNames = nil
	k := d.agentQuestions
	d.releaseDirectoryLock()
	if release != nil {
		release()
	}
	drainRetiredAgentUpdateQuestions(k, retired)
	if free != nil {
		for _, r := range released {
			free(r.ctx, r.name, r.program)
		}
	}
}

// releaseDirectoryLock is the mutex release shared by canceled admission,
// the fenced cleanup owner and the two projections under Book or provider
// custody. Queued retirements stay with unlock and unlockWithProviderFence.
func (d *applicationDirectory) releaseDirectoryLock() {
	d.mu.Unlock()
}

func appChange(outcome wire.ApplicationOutcome, reason string) wire.ApplicationChange {
	return wire.ApplicationChange{Outcome: outcome, Reason: reason}
}
func (d *applicationDirectory) notifyLocked() {
	d.notifyDirectoryLocked()
	d.recheckMessagesLocked()
}

func (d *applicationDirectory) notifyDirectoryLocked() {
	close(d.changed)
	d.changed = make(chan struct{})
	d.gate.Advance()
}

func (d *applicationDirectory) recheckMessagesLocked() {
	d.recheckMessageReceiverLocked("")
}

func (d *applicationDirectory) recheckMessageReceiverLocked(receiver string) {
	if d.messageRecheck != nil {
		d.messageRecheck.Request()
	}
	if d.messageProgressChanged != nil {
		d.messageProgressChanged(receiver)
	}
}

// loginState reads the account's confirmed registrations and their change
// signal together. Pending self-registrations, presence and provider Registry
// declarations do not establish the person's choice to keep an application.
func (d *applicationDirectory) loginState(ctx context.Context) (applicationLoginState, error) {
	if !d.lock(ctx) {
		return applicationLoginState{}, ctx.Err()
	}
	defer d.unlock()
	state := applicationLoginState{changed: d.changed}
	for name := range d.descriptors {
		if d.v3 != nil {
			if e, ok := d.v3.entries[name]; ok && e.servesApplication(name) {
				if e.State != "pending" && e.State != "removing" {
					state.enabled = true
					break
				}
				continue
			}
		}
		if mark, pending := d.unconfirmed[name]; !pending || !mark.genericPending() {
			state.enabled = true
			break
		}
	}
	return state, nil
}

// register adds a descriptor. A holder of application.manage registers another
// program's descriptor; a program registers its own descriptor under
// application.register_self, which the account-wide registration default
// permits unless the program's own rule or the switch refuses it
// (APPLICATIONS.md, rights RIGHTS-R22).
func (d *applicationDirectory) register(ctx context.Context, s rights.Subject, v wire.ApplicationDescriptor) wire.ApplicationChange {
	return d.registerFrom(ctx, s, asks.Publisher{}, v)
}

// registerFrom is register with the publisher bound from the registering
// connection, which the question about a self-registration shows.
func (d *applicationDirectory) registerFrom(ctx context.Context, s rights.Subject, publisher asks.Publisher, v wire.ApplicationDescriptor) wire.ApplicationChange {
	change, _ := d.registerWithCreation(ctx, s, publisher, v)
	return change
}

// registerWithCreation reports whether this call created the operator's entry.
// The directory has released its lock by the time the result is returned.
func (d *applicationDirectory) registerWithCreation(ctx context.Context, s rights.Subject, publisher asks.Publisher, v wire.ApplicationDescriptor) (wire.ApplicationChange, bool) {
	return d.registerWithCreationChecked(ctx, s, publisher, v, nil)
}

func (d *applicationDirectory) registerWithCreationChecked(ctx context.Context, s rights.Subject, publisher asks.Publisher, v wire.ApplicationDescriptor, recheck func() error) (wire.ApplicationChange, bool) {
	return d.registerWithCreationHeld(ctx, s, publisher, v, recheck, nil, nil)
}

// registerWithCreationHeld is registerWithCreationChecked. A registration
// refused while its name waits for the person is held and applied after
// Allow. still is set when this call is that apply: it holds nothing, reads
// the program image the refusal read, held, refuses when either read failed,
// and stores the entry only while
// still reports true under the directory lock.
func (d *applicationDirectory) registerWithCreationHeld(ctx context.Context, s rights.Subject, publisher asks.Publisher, v wire.ApplicationDescriptor, recheck func() error, still func() bool, held *applicationLegacyPin) (wire.ApplicationChange, bool) {
	applying := still != nil
	// A descriptor names a program file the runtime opens to pin and later
	// starts outside every box. A caller inside an OA box (identity ID-O1)
	// reaches files only through its grants, and its registration is refused
	// whatever rights say (box admission ruling §3 condition 3).
	if identity.ValidOneBoxSubject(s.Program) {
		return appChange(wire.ApplicationOutcomeForbidden, "box"), false
	}
	own := validApplicationDescriptor(v) && samePrograms(s.Program, identity.NormalizeSubjectProgram(v.Program))
	action := ActionApplicationManage
	if own {
		action = ActionApplicationRegisterSelf
	}
	if out := d.authorized(ctx, s, action, "account"); out != wire.ApplicationOutcomeApplied {
		return appChange(out, ""), false
	}
	if !validApplicationDescriptor(v) {
		return appChange(wire.ApplicationOutcomeInvalid, "descriptor"), false
	}
	v.Program = identity.NormalizeSubjectProgram(v.Program)
	if !validApplicationDescriptor(v) || !own && samePrograms(s.Program, v.Program) {
		return appChange(wire.ApplicationOutcomeInvalid, "descriptor"), false
	}
	// A title that reads as OpenAbstractions is refused on both paths; an
	// entry stored before this check keeps loading (appservice.ReservedApplicationTitle).
	if appservice.ReservedApplicationTitle(v.Title) {
		return appChange(wire.ApplicationOutcomeInvalid, "title"), false
	}
	if own && !catalogueReadable() {
		return appChange(wire.ApplicationOutcomeInvalid, "name"), false
	}
	// The program's signer or image pin is read once, before the lock.
	pin := d.observeLegacyPin(ctx, v.Program)
	if still != nil && (pin == nil || held == nil || !reflect.DeepEqual(*pin, *held)) {
		slog.Info("applications: the held registration was dropped: the program's image changed", "app", v.Name, "program", v.Program)
		return appChange(wire.ApplicationOutcomeConflict, "changed"), false
	}
	if d.removedLegacyBeforeName(ctx, v, pin) {
		return appChange(wire.ApplicationOutcomeForbidden, "removed"), false
	}
	if d.receiveGrant != nil {
		// The operator path checks the registered program's name the same
		// way; the question names that program, not the operator.
		named, namedPublisher := s, func() asks.Publisher { return publisher }
		if !own {
			named, namedPublisher = rights.Subject{Account: s.Account, Program: v.Program}, func() asks.Publisher { return asks.Publisher{} }
		}
		grant := func(ctx context.Context, s rights.Subject, publisher func() asks.Publisher, name string, code identity.Code, proof identity.Proof) (string, string) {
			return d.receiveGrant(ctx, s, publisher, name, code, proof), ""
		}
		if d.receiveGrantAsked != nil {
			grant = d.receiveGrantAsked
		}
		if refusal, question := grant(withDeclaredHostCaller(ctx, own), named, namedPublisher, v.Name, identity.Code{}, identity.ProofUnsigned); refusal != "" {
			if refusal == receiveNamePending && !applying {
				via := "operator"
				if own {
					via = "self"
				}
				d.holdLegacyNamePending(s, named, via, question, publisher, v, pin, via == "operator" && heldPanelCaller(ctx))
			}
			return appChange(wire.ApplicationOutcomeForbidden, refusal), false
		}
	}
	if recheck != nil {
		finish, err := d.hostBindingOwner.Load().joinStartupHostMutation(ctx, false)
		if err != nil {
			return appChange(wire.ApplicationOutcomeUnavailable, "persistence"), false
		}
		defer finish()
		if ctx.Err() != nil {
			return appChange(wire.ApplicationOutcomeUnavailable, "persistence"), false
		}
		if err := recheck(); err != nil {
			return appChange(wire.ApplicationOutcomeForbidden, ""), false
		}
		if out := d.authorized(ctx, s, action, "account"); out != wire.ApplicationOutcomeApplied {
			return appChange(out, ""), false
		}
	}
	// Registration asks nothing: the entry is registered.
	change, created := d.addDescriptorGuarded(ctx, v, nil, pin, still)
	if change.Outcome == wire.ApplicationOutcomeApplied && !applying {
		d.pending.withdraw(v.Program, v.Name)
	}
	if own && change.Outcome == wire.ApplicationOutcomeApplied {
		if d.registeredSelf != nil {
			d.registeredSelf(v.Name)
		}
	}
	return change, created && !own
}

// addDescriptor stores a checked descriptor under the directory lock, marked
// unconfirmed with mark when its own program registered it (mark not nil). A
// program has at most one unconfirmed entry: a second self-registration
// while one awaits the person is a conflict, reason "unconfirmed".
func (d *applicationDirectory) addDescriptor(ctx context.Context, v wire.ApplicationDescriptor, mark *selfMark) wire.ApplicationChange {
	change, _ := d.addDescriptorPinned(ctx, v, mark, nil)
	return change
}

// addDescriptorPinned is addDescriptor with the incoming program's pin, nil
// when none could be read: a new entry records it, and an update must carry
// the entry's recorded one (updateSameProgramLocked).
func (d *applicationDirectory) addDescriptorPinned(ctx context.Context, v wire.ApplicationDescriptor, mark *selfMark, pin *applicationLegacyPin) (wire.ApplicationChange, bool) {
	return d.addDescriptorGuarded(ctx, v, mark, pin, nil)
}

// addDescriptorGuarded is addDescriptorPinned that, with still set, stores
// nothing unless still reports true under the directory lock.
func (d *applicationDirectory) addDescriptorGuarded(ctx context.Context, v wire.ApplicationDescriptor, mark *selfMark, pin *applicationLegacyPin, still func() bool) (wire.ApplicationChange, bool) {
	if !d.lock(ctx) {
		return appChange(wire.ApplicationOutcomeUnavailable, ""), false
	}
	defer d.unlock()
	if still != nil {
		// A held apply never replaces an entry registered since its refusal.
		if _, exists := d.descriptors[v.Name]; exists || !still() {
			return appChange(wire.ApplicationOutcomeConflict, "changed"), false
		}
	}
	if d.refuseRemovedLegacyLocked(ctx, v, pin) {
		return appChange(wire.ApplicationOutcomeForbidden, "removed"), false
	}
	if d.messageBlock != nil {
		return d.publishMessageLegacyLocked(ctx, v, mark, pin)
	}
	if existing, ok := d.descriptors[v.Name]; ok {
		return d.updateSameProgramLocked(ctx, existing, v, pin), false
	}
	if d.v3 != nil && d.v3.holds.names[v.Name] {
		// A set-aside entry the person disabled or is removing keeps its
		// name (registry_v3_set_aside.go).
		return appChange(wire.ApplicationOutcomeConflict, "name"), false
	}
	if mark != nil && len(d.unconfirmedOfLocked(v.Program)) > 0 {
		return appChange(wire.ApplicationOutcomeConflict, "unconfirmed"), false
	}
	if len(d.descriptors) >= 64 {
		return appChange(wire.ApplicationOutcomeUnavailable, "capacity"), false
	}
	finish := d.hostBindingOwner.Load().reserveStartupHostMutation()
	if finish == nil {
		return appChange(wire.ApplicationOutcomeUnavailable, "persistence"), false
	}
	defer finish()
	// The pin and the mark are written before the descriptor: a left-over
	// pin or mark for a name with no descriptor binds nothing, and the next
	// registration rewrites it.
	if err := d.setLegacyPinLocked(ctx, v.Name, pin); err != nil {
		return appChange(wire.ApplicationOutcomeUnavailable, "persistence"), false
	}
	var err error
	if mark != nil {
		err = d.setMarkLocked(ctx, v.Name, *mark)
	} else {
		err = d.clearMarkLocked(ctx, v.Name)
	}
	if err != nil {
		return appChange(wire.ApplicationOutcomeUnavailable, "persistence"), false
	}
	next := maps.Clone(d.descriptors)
	next[v.Name] = v
	if err := d.persistLocked(ctx, next); err != nil {
		return appChange(wire.ApplicationOutcomeUnavailable, "persistence"), false
	}

	d.notifyLocked()
	d.generations[v.Name]++
	return appChange(wire.ApplicationOutcomeApplied, ""), true
}

// updateSameProgramLocked answers a registration under a name already taken.
// Register is create-only: the same program registering again updates its
// descriptor and keeps the entry's confirmation and marks, when it carries
// the entry's recorded signer or image pin (application_legacy_pins.go). Any
// other program, and the same path holding another identity, is refused with
// conflict and the entry stays as it is. A path-only entry recorded before
// pins existed takes the incoming pin on this first adoption; until it is
// pinned, a change to its start arguments or activation is refused, and the
// person's Connect in Apps replaces it. An applications@3 entry changes only
// through its own revision. The caller holds the lock.
func (d *applicationDirectory) updateSameProgramLocked(ctx context.Context, existing, v wire.ApplicationDescriptor, pin *applicationLegacyPin) wire.ApplicationChange {
	if d.v3 != nil {
		if e, ok := d.v3.entries[v.Name]; ok && (e.servesApplication(v.Name) || e.LegacyJoin.Commit != "") {
			return appChange(wire.ApplicationOutcomeConflict, "name")
		}
	}
	if !samePrograms(existing.Program, v.Program) {
		return appChange(wire.ApplicationOutcomeConflict, "name")
	}
	if mark, ok := d.unconfirmed[v.Name]; ok && (mark.Removing || mark.Agent != nil) {
		return appChange(wire.ApplicationOutcomeConflict, "name")
	}
	recorded, pinned := d.pins[v.Name]
	switch {
	case pinned && (pin == nil || !sameApplicationLegacyContinuity(recorded, *pin)):
		return appChange(wire.ApplicationOutcomeConflict, "identity")
	case !pinned && !sameActivation(existing.Activation, v.Activation):
		return appChange(wire.ApplicationOutcomeConflict, "identity")
	case !pinned && pin != nil:
		finish := d.hostBindingOwner.Load().reserveStartupHostMutation()
		if finish == nil {
			return appChange(wire.ApplicationOutcomeUnavailable, "persistence")
		}
		defer finish()
		if err := d.setLegacyPinLocked(ctx, v.Name, pin); err != nil {
			return appChange(wire.ApplicationOutcomeUnavailable, "persistence")
		}
	}
	if reflect.DeepEqual(existing, v) {
		return appChange(wire.ApplicationOutcomeApplied, "")
	}
	next := maps.Clone(d.descriptors)
	next[v.Name] = v
	if err := d.persistLocked(ctx, next); err != nil {
		return appChange(wire.ApplicationOutcomeUnavailable, "persistence")
	}
	d.notifyLocked()
	d.generations[v.Name]++
	return appChange(wire.ApplicationOutcomeApplied, "")
}

func (d *applicationDirectory) remove(ctx context.Context, s rights.Subject, name string) wire.ApplicationChange {
	defer d.settleAgentAdmissionChange(ctx)()
	if out := d.authorized(ctx, s, ActionApplicationManage, "account"); out != wire.ApplicationOutcomeApplied {
		return appChange(out, "")
	}
	if !providerName.MatchString(name) {
		return appChange(wire.ApplicationOutcomeInvalid, "application")
	}
	if !d.lock(ctx) {
		return appChange(wire.ApplicationOutcomeUnavailable, "")
	}
	defer d.unlock()
	if d.v3 != nil {
		if e, ok := d.v3.entries[name]; ok && (e.servesApplication(name) || e.LegacyJoin.Commit != "") {
			return appChange(wire.ApplicationOutcomeConflict, "applications_v3")
		}
	}
	if _, ok := d.descriptors[name]; !ok {
		return appChange(wire.ApplicationOutcomeUnknown, "")
	}
	started := time.Now()
	outcome, err := d.removeLocked(ctx, name)
	if outcome != wire.ApplicationOutcomeApplied || err != nil {
		// A removed entry whose mark, pin or Setup Keep could not be
		// cleared answers unavailable: the descriptor is gone and those
		// records remain.
		log.Printf("applications: removing %s answered unavailable after %v: %v", name, time.Since(started).Round(time.Millisecond), err)
		return appChange(wire.ApplicationOutcomeUnavailable, "persistence")
	}
	return appChange(outcome, "")
}

// removeLocked removes the registered entry name, its mark, its presence and
// its activation attempt. The caller holds the directory lock. After the
// descriptor is removed, a failure to clear its mark, legacy pin or Setup
// Keep record returns with outcome applied and the joined error.
func (d *applicationDirectory) removeLocked(ctx context.Context, name string) (wire.ApplicationOutcome, error) {
	// Every step writes: the removal and its record cleanup finish together.
	ctx, cancel := durableFinish(ctx)
	defer cancel()
	program := d.descriptors[name].Program
	expected := d.base
	if d.pendingEnds != nil {
		if err := d.finishRefusalsLocked(ctx, d.pendingEnds); err != nil {
			return wire.ApplicationOutcomeUnavailable, err
		}
	}
	if err := d.withRegistrationAtBaseLocked(ctx, func(legacy map[string]wire.ApplicationDescriptor) error {
		if err := d.endProgramLocked(ctx, program, legacy); err != nil {
			return err
		}
		return d.removeEnrollmentPlacesLocked(ctx, name)
	}, nil, false, false, &expected); err != nil {
		return wire.ApplicationOutcomeUnavailable, err
	}
	if d.forgetUpgradeConnect != nil {
		if err := d.forgetUpgradeConnect(ctx, name); err != nil {
			return wire.ApplicationOutcomeUnavailable, err
		}
	}
	if d.messageBlock != nil || d.unconfirmed[name].Agent != nil && d.unconfirmed[name].Agent.UpdateReservation != "" {
		if err := d.removeMessageLegacyLocked(ctx, name); err != nil {
			return wire.ApplicationOutcomeUnavailable, err
		}
	} else {
		next := maps.Clone(d.descriptors)
		delete(next, name)
		if err := d.persistLocked(ctx, next); err != nil {
			return wire.ApplicationOutcomeUnavailable, err
		}
	}
	records := d.clearRemovedRecordsLocked(ctx, name)
	d.releasedNames = append(d.releasedNames, releasedReceiver{ctx: context.WithoutCancel(ctx), name: name, program: program})

	for key, l := range d.instances {
		if l.application == name {
			d.removeInstanceLocked(key)
		}
	}
	if attempt := d.attempts[name]; attempt != nil {
		d.generations[name]++
		result := activationResult(wire.ApplicationActivationOutcomeDisabled, "descriptor_removed")
		if attempt.completed {
			tombstone := &applicationActivationAttempt{done: make(chan struct{}), result: result, completed: true, generation: attempt.generation, session: attempt.session, readinessMs: attempt.readinessMs, expires: attempt.expires}
			close(tombstone.done)
			d.attempts[name] = tombstone
		} else {
			d.completeActivationLocked(name, attempt, result, true)
		}
	} else {
		delete(d.generations, name)
	}
	d.notifyLocked()
	return wire.ApplicationOutcomeApplied, records
}

// clearRemovedRecordsLocked clears the mark and legacy pin of the removed
// entry name and joins every failure.
func (d *applicationDirectory) clearRemovedRecordsLocked(ctx context.Context, name string) error {
	var errs []error
	if err := d.clearMarkLocked(ctx, name); err != nil {
		errs = append(errs, fmt.Errorf("clearing the mark of removed application %s: %w", name, err))
	}
	if err := d.setLegacyPinLocked(ctx, name, nil); err != nil {
		errs = append(errs, fmt.Errorf("clearing the legacy pin of removed application %s: %w", name, err))
	}
	if err := d.removeEnrollmentPlacesLocked(ctx, name); err != nil {
		errs = append(errs, fmt.Errorf("clearing the enrollment place of removed application %s: %w", name, err))
	}
	return errors.Join(errs...)
}

// askConfirmation answers the deprecated AskConfirmation: a registered entry
// reads applied and an unknown name unknown. Only an unsigned program's
// image, which waits for the person's review, or a removal in progress has
// a question to raise.
func (d *applicationDirectory) askConfirmation(ctx context.Context, s rights.Subject, name string) wire.ApplicationChange {
	if out := d.authorized(ctx, s, ActionApplicationManage, "account"); out != wire.ApplicationOutcomeApplied {
		return appChange(out, "")
	}
	if !providerName.MatchString(name) {
		return appChange(wire.ApplicationOutcomeInvalid, "application")
	}
	if !d.lock(ctx) {
		return appChange(wire.ApplicationOutcomeUnavailable, "")
	}
	_, ok := d.descriptors[name]
	waiting := false
	if d.v3 != nil {
		if e, exists := d.v3.entries[name]; exists {
			waiting = e.State == "pending" || e.State == "removing"
		}
	}
	d.unlock()
	if !ok {
		return appChange(wire.ApplicationOutcomeUnknown, "")
	}
	if !waiting {
		return appChange(wire.ApplicationOutcomeApplied, "")
	}
	if d.askKeep == nil {
		return appChange(wire.ApplicationOutcomeUnavailable, "questions")
	}
	if err := d.askKeep(name); err != nil {
		return appChange(wire.ApplicationOutcomeUnavailable, "questions")
	}
	return appChange(wire.ApplicationOutcomeApplied, "")
}

// selfEntry is the unconfirmed entry name with its mark.
func (d *applicationDirectory) selfEntry(name string) (wire.ApplicationDescriptor, selfMark, bool) {
	d.mu.Lock()
	defer d.unlock()
	if d.v3 != nil {
		if e, ok := d.v3.entries[name]; ok {
			return d.applicationV3SelfEntryLocked(name, e)
		}
	}
	v, ok := d.descriptors[name]
	mark, unconfirmed := d.unconfirmed[name]
	if !ok && mark.Removing {
		v = wire.ApplicationDescriptor{Name: name, Program: mark.Program}
	}
	return v, mark, (ok || mark.Removing) && unconfirmed && mark.genericPending()
}

// registeredName reports whether an application of name is registered now.
func (d *applicationDirectory) registeredName(name string) bool {
	d.mu.Lock()
	defer d.unlock()
	if d.v3 != nil {
		if _, ok := d.v3.entries[name]; ok {
			return true
		}
	}
	_, ok := d.descriptors[name]
	return ok
}

// applicationTitle is the registered title of the application name, empty
// when none is registered.
func (d *applicationDirectory) applicationTitle(name string) string {
	d.mu.Lock()
	defer d.unlock()
	return d.descriptors[name].Title
}

// applicationDisplayTitleForProgram is the name a person reads for the app
// whose program is program (appservice.DisplayTitle), or the empty string
// when none is registered.
func (d *applicationDirectory) applicationDisplayTitleForProgram(program string) string {
	name := d.applicationNameForProgram(program, false)
	if name == "" {
		return ""
	}
	d.mu.Lock()
	defer d.unlock()
	return appservice.DisplayTitle(d.descriptors[name])
}

// applicationTitleForProgram is the registered title of an app whose program
// is program, or the empty string when none is registered.
func (d *applicationDirectory) applicationTitleForProgram(program string) string {
	name := d.applicationNameForProgram(program, true)
	if name == "" {
		return ""
	}
	return d.applicationTitle(name)
}

// applicationNameForProgram is the registered name of the app whose program
// is program; titled limits it to entries with a title.
func (d *applicationDirectory) applicationNameForProgram(program string, titled bool) string {
	d.mu.Lock()
	defer d.unlock()
	for candidate, v := range d.descriptors {
		if samePrograms(v.Program, program) && (!titled || v.Title != "") {
			return candidate
		}
	}
	if d.v3 != nil {
		for candidate, e := range d.v3.entries {
			if e.servesApplication(candidate) && samePrograms(d.v3.files[candidate].Source.Program, program) {
				return candidate
			}
		}
	}
	return ""
}

// selfEntries lists the unconfirmed entries with their marks.
func (d *applicationDirectory) selfEntries() map[string]selfMark {
	d.mu.Lock()
	defer d.unlock()
	out := map[string]selfMark{}
	if d.v3 != nil {
		for name, e := range d.v3.entries {
			if _, mark, ok := d.applicationV3SelfEntryLocked(name, e); ok {
				out[name] = mark
			}
		}
	}
	for name, mark := range d.unconfirmed {
		if strings.HasPrefix(mark.Question, messageRemovalQuestion) {
			continue
		}
		if !mark.genericPending() {
			continue
		}
		if _, ok := d.descriptors[name]; ok || mark.Removing {
			out[name] = mark
		}
	}
	return out
}

// ownedLocked reports whether name is unconfirmed, registered by program,
// with question as its registration's question.
func (d *applicationDirectory) ownedLocked(name, program, question string) bool {
	if d.v3 != nil {
		if e, ok := d.v3.entries[name]; ok {
			return (e.State == "pending" || e.State == "removing") && question != "" && e.Question == question && samePrograms(d.v3.files[name].Source.Program, program)
		}
	}
	v, ok := d.descriptors[name]
	mark, unconfirmed := d.unconfirmed[name]
	return ok && unconfirmed && mark.genericPending() && !mark.Removing && samePrograms(v.Program, program) && question != "" && mark.Question == question
}

// setQuestion records question as the one asked for the unconfirmed entry
// name of program. It reports whether the entry was still there.
func (d *applicationDirectory) setQuestion(ctx context.Context, name, program, question string) bool {
	if !d.lock(ctx) {
		return false
	}
	defer d.unlock()
	if d.v3 != nil {
		if _, ok := d.v3.entries[name]; ok {
			return false
		}
	}
	v, ok := d.descriptors[name]
	mark, unconfirmed := d.unconfirmed[name]
	if !ok || !unconfirmed || !mark.genericPending() || mark.Removing || !samePrograms(v.Program, program) {
		return false
	}
	mark.Question = question
	return d.setMarkLocked(ctx, name, mark) == nil
}

// owned reports whether question is the current registration's question
// about the unconfirmed entry name of program.
func (d *applicationDirectory) owned(name, program, question string) bool {
	d.mu.Lock()
	defer d.unlock()
	return d.ownedLocked(name, program, question)
}

// keepOwned marks the entry name confirmed on the person's Keep to question,
// when that is still the question of the entry's current registration. It
// reports whether it changed.
func (d *applicationDirectory) keepOwned(ctx context.Context, name, program, question string) bool {
	if !d.lock(ctx) {
		return false
	}
	locked := true
	defer func() {
		if locked {
			d.unlock()
		}
	}()
	if d.v3 != nil {
		if e, ok := d.v3.entries[name]; ok {
			if e.LegacyJoin.Predecessor == "" {
				if e.State == "enabled" && e.OwnKeep.Question == question &&
					e.OwnKeep.CommittedRevision == e.Revision && samePrograms(d.v3.files[name].Source.Program, program) {
					return true
				}
				return d.changeApplicationV3QuestionLocked(ctx, name, program, question, "", "enabled")
			}
			var proof *declarationJoinProof
			if predecessor, exists := d.descriptors[name]; exists {
				file := d.v3.files[name]
				d.unlock()
				locked = false
				var err error
				proof, err = d.holdDeclarationJoin(ctx, file, predecessor)
				if err != nil {
					return false
				}
				defer proof.Close()
				if !d.lock(ctx) {
					return false
				}
				locked = true
			}
			return d.keepDeclarationLegacyLocked(ctx, name, program, question, proof)
		}
	}
	if !d.ownedLocked(name, program, question) {
		return false
	}
	if d.clearMarkLocked(ctx, name) != nil {
		return false
	}
	d.notifyLocked()
	return true
}

// removeOwned removes, on the person's Remove to question, every unconfirmed
// entry of program, when question is still the question of name's current
// registration. It reports whether it removed name, and every failure to
// remove an entry or clear its records.
func (d *applicationDirectory) removeOwned(ctx context.Context, name, program, question string) (bool, error) {
	if !d.lock(ctx) {
		return false, ctx.Err()
	}
	defer d.unlock()
	if d.v3 != nil {
		if _, ok := d.v3.entries[name]; ok {
			return false, nil // @3 person Remove must reserve its Rights-block intent.
		}
	}
	if !d.ownedLocked(name, program, question) {
		return false, nil
	}
	removed := false
	var errs []error
	for _, other := range d.unconfirmedOfLocked(program) {
		outcome, err := d.removeLocked(ctx, other)
		if err != nil {
			errs = append(errs, err)
		}
		if outcome == wire.ApplicationOutcomeApplied && other == name {
			removed = true
		}
	}
	return removed, errors.Join(errs...)
}

// persistLocked uses the shared CAS provider for synced atomic replacement.
// Another writer changing the same root is refused instead of losing its update.
func (d *applicationDirectory) persistLocked(ctx context.Context, next map[string]wire.ApplicationDescriptor) error {
	provider := d.hostBindingOwner.Load()
	finish := provider.reserveStartupHostMutation()
	if finish == nil {
		return errHostAdoptionActive
	}
	defer finish()
	// A descriptor write can alter an agent admission (agentAdmissionChanged).
	defer d.agentAdmissionChanged()
	var peers *messagePeerFacts
	if prior := d.roles.Load(); prior != nil {
		peers = prior.messagePeers
	}
	d.roles.Store(nil)
	legacy := maps.Clone(next)
	if d.v3 != nil {
		for name, entry := range d.v3.entries {
			if entry.servesApplication(name) {
				delete(legacy, name)
			}
		}
		for name := range legacy {
			if _, kept := d.descriptors[name]; !kept && d.v3.holds.names[name] {
				// A set-aside entry the person disabled or is removing
				// keeps its name (registry_v3_set_aside.go).
				d.roles.Store(nil)
				return errors.New("applications: the name belongs to a set-aside entry")
			}
		}
	}
	raw, err := json.Marshal(legacy)
	if err != nil {
		return err
	}
	if err = rawcas.ChangeLimitContext(ctx, filepath.Join(d.dir, "descriptors.json"), d.store.MaxBytes, func(current []byte) ([]byte, error) {
		if (current == nil) != (d.base.Data == nil) || !bytes.Equal(current, d.base.Data) {
			return nil, rawcas.ErrMoved
		}
		currentLegacy, e := decodeLegacyApplications(current)
		if e != nil {
			return nil, e
		}
		marks, _, e := d.readSelfMarksAtDescriptorLocked(ctx)
		if e != nil {
			return nil, e
		}
		for name, mark := range marks {
			if mark.Agent != nil && mark.Agent.UpdateReservation != "" && !reflect.DeepEqual(currentLegacy[name], legacy[name]) {
				return nil, errors.New("applications: connection update reserved")
			}
		}
		for name, mark := range marks {
			if mark.Removing {
				if strings.HasPrefix(mark.Question, messagePublicationQuestion) {
					candidate, exists := legacy[name]
					actual, e := legacyApplicationRemovalRevision(candidate, mark)
					if !exists || e != nil || actual != mark.RemovalRevision {
						return nil, errors.New("applications: publication intent changed")
					}
				}
				if descriptor, active := currentLegacy[name]; active {
					before, e := legacyApplicationRemovalRevision(descriptor, mark)
					if e != nil || before != mark.RemovalRevision {
						return nil, errors.New("applications: corrupt Remove intent")
					}
					replacement, exists := legacy[name]
					if !exists {
						return nil, errors.New("applications: Remove intent reserved")
					}
					after, e := legacyApplicationRemovalRevision(replacement, mark)
					if e != nil || before != after {
						return nil, errors.New("applications: Remove intent reserved")
					}
				}
			}
		}
		if d.v3 == nil {
			b, e := rawcas.ReadLimitContext(ctx, filepath.Join(filepath.Dir(d.dir), "applications-v3", "registrations", "index.json"), applicationV3IndexLimit)
			if e != nil {
				return nil, e
			}
			if b != nil {
				return nil, errors.New("applications@3: owner unavailable")
			}
		} else {
			if err := d.v3.readLocked(ctx, nil); err != nil {
				return nil, err
			}
			// Publish a verified retirement before an unrelated write can
			// change those exact descriptor bytes. If the predecessor is
			// still present, this read cannot retire it.
			if _, _, err := d.advanceDeclarationJoinsLocked(ctx, currentLegacy, current, current, ctx.Err); err != nil {
				return nil, err
			}
			if len(legacy)+len(d.v3.entries)-d.overlappingLegacyRows(legacy) > 64 {
				return nil, errors.New("applications: shared capacity")
			}
			for _, name := range d.declarationStageNames() {
				if !reflect.DeepEqual(currentLegacy[name], legacy[name]) {
					if err := d.checkDeclarationJoinEditLocked(name); err != nil {
						return nil, err
					}
				}
			}
			for name, entry := range d.v3.entries {
				if _, ok := legacy[name]; ok && entry.servesApplication(name) {
					return nil, errors.New("applications: applications@3 collision")
				}
				if entry.servesApplication(name) && (entry.State == "pending" || entry.State == "removing") {
					for n, mark := range d.unconfirmed {
						if descriptor, ok := legacy[n]; ok && mark.pendingOwnership() && applicationRegistrationPrograms(mark.boundProgram(descriptor), d.v3.files[name].Source.Program, mark.ProgramKey, d.v3.files[name].Source.FileKey) {
							return nil, errors.New("applications: shared unconfirmed")
						}
					}
				}
			}
		}
		return raw, nil
	}); err != nil {
		return err
	}
	d.base = cas.Value{Data: raw}
	if d.v3 != nil {
		if err := d.projectApplicationV3Locked(legacy); err != nil {
			return err
		}
		roles, err := d.projectRolesLocked()
		if err != nil {
			return err
		}
		d.publishRoles(roles, peers)
		return nil
	}
	d.descriptors = next
	return nil
}

var applicationContextName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

func validApplicationPresence(p wire.ApplicationPresence) bool {
	if !applicationEncodedFits(p, 2048) || !providerName.MatchString(p.Application) || len(p.Instance) > 128 || p.LeaseMs < 1000 || p.LeaseMs > 60000 || len(p.Interfaces) > 16 || len(p.Contexts) > 32 {
		return false
	}
	seen := map[string]bool{}
	for _, v := range p.Interfaces {
		if !validApplicationInterface(v) || seen[v.Name] {
			return false
		}
		seen[v.Name] = true
	}
	clear(seen)
	for _, v := range p.Contexts {
		if !applicationContextName.MatchString(v.Name) || seen[v.Name] || len(v.Title) > 256 || len(v.Revision) > 256 {
			return false
		}
		seen[v.Name] = true
	}
	return true
}
func (d *applicationDirectory) wakeInboxPresenceLocked() {
	if b := d.nativeInboxes; b != nil {
		b.wakeWatchLocked()
	}
}

func (d *applicationDirectory) wakePresenceDeadlineLocked() {
	d.wakeInboxPresenceLocked()
	select {
	case d.presenceDeadlineChanged <- struct{}{}:
	default:
	}
}

func (d *applicationDirectory) removeInstanceLocked(instance string) {
	if hold := d.instances[instance].hold; hold != nil {
		hold.finish(wire.ApplicationOutcomeStale)
	}
	delete(d.instances, instance)
	d.wakePresenceDeadlineLocked()
}

func (d *applicationDirectory) expireLocked() {
	d.expireLockedAt(d.now())
}

func (d *applicationDirectory) expireLockedAt(now time.Time) {
	for id, l := range d.instances {
		if l.expiredAt(now) {
			d.recordPresenceEndLocked(l, applicationPresenceLapsed)
			d.removeInstanceLocked(id)
			// A lapsed receiver may now need a start; progress rechecks it.
			d.recheckMessageReceiverLocked(l.application)
		}
	}
	d.expireNativeInboxesLocked()
}
func (d *applicationDirectory) announce(ctx context.Context, s rights.Subject, p wire.ApplicationPresence) wire.ApplicationChange {
	return d.announceInSession(ctx, s, "test", p)
}

func (d *applicationDirectory) announceInSession(ctx context.Context, s rights.Subject, session string, p wire.ApplicationPresence) wire.ApplicationChange {
	return d.announceFromProcess(ctx, s, session, nil, p)
}

// announceFromProcess announces for the caller's process when proc is known.
func (d *applicationDirectory) announceFromProcess(ctx context.Context, s rights.Subject, session string, proc *identity.Process, p wire.ApplicationPresence) wire.ApplicationChange {
	return d.announceFromCaller(ctx, s, session, proc, proc, p)
}

func (d *applicationDirectory) announceFromCaller(ctx context.Context, s rights.Subject, session string, proc, announcer *identity.Process, p wire.ApplicationPresence) wire.ApplicationChange {
	p = fitApplicationPresence(p)
	if !validApplicationPresence(p) {
		return appChange(wire.ApplicationOutcomeInvalid, "presence")
	}
	if session == "" {
		return appChange(wire.ApplicationOutcomeForbidden, "")
	}
	if out := d.authorized(ctx, s, ActionApplicationAnnounce, "app:"+p.Application); out != wire.ApplicationOutcomeApplied {
		return appChange(out, "")
	}
	if !d.lock(ctx) {
		return appChange(wire.ApplicationOutcomeUnavailable, "")
	}
	defer d.unlock()
	// Ownership is decided before anything changes: a name the caller's
	// program does not own, registered or not, answers forbidden alike and
	// touches no entry and no activation attempt, so another program can
	// neither learn which names exist nor end someone's start.
	v, ok := d.descriptors[p.Application]
	if !ok || !samePrograms(v.Program, s.Program) {
		return appChange(wire.ApplicationOutcomeForbidden, "")
	}
	d.expireLocked()
	id := p.Instance
	var agentAdmission *applicationAgentAdmission
	var previousContexts []wire.ApplicationContext
	var hold *applicationPresenceHold
	var process identity.Process
	hasProcess := proc != nil
	if hasProcess {
		process = *proc
	}
	if id != "" {
		old, ok := d.instances[id]
		if !ok {
			return appChange(wire.ApplicationOutcomeStale, "")
		}
		if old.application != p.Application || old.owner.Account != s.Account || !samePrograms(old.owner.Program, s.Program) || old.session != session {
			return appChange(wire.ApplicationOutcomeForbidden, "")
		}
		agentAdmission = old.agentAdmission
		previousContexts = old.value.Contexts
		process, hasProcess = old.process, old.hasProcess
		announcer, hold = old.announcer, old.hold
	} else {
		// The same process's older instance of the same key never counts
		// against capacity: one that never opened an inbox goes now, one that
		// did goes at the new instance's inbox takeover (ruling 2026-11-26, 6).
		names := append([]wire.ApplicationContext{}, p.Contexts...)
		sort.Slice(names, func(i, j int) bool { return names[i].Name < names[j].Name })
		key := applicationLease{application: p.Application, owner: s, session: session, process: process, hasProcess: hasProcess, value: wire.ApplicationInstance{Contexts: names}}
		own := 0
		for oldID, old := range d.instances {
			if !old.sameInstanceKey(key) {
				continue
			}
			if d.instanceOpenedLocked(oldID) {
				own++
			} else {
				d.removeInstanceLocked(oldID)
			}
		}
		if len(d.instances)-own >= 128 {
			return appChange(wire.ApplicationOutcomeUnavailable, "capacity")
		}
		token, err := applicationToken()
		if err != nil {
			return appChange(wire.ApplicationOutcomeUnavailable, "")
		}
		id = d.epoch + "." + token
	}
	interfaces := append([]wire.ApplicationInterface{}, p.Interfaces...)
	contexts := append([]wire.ApplicationContext{}, p.Contexts...)
	sort.Slice(interfaces, func(i, j int) bool { return interfaces[i].Name < interfaces[j].Name })
	sort.Slice(contexts, func(i, j int) bool { return contexts[i].Name < contexts[j].Name })
	leaseSpan := time.Duration(p.LeaseMs) * time.Millisecond
	deadline := d.now().Add(leaseSpan)
	d.instances[id] = applicationLease{
		application: p.Application, owner: s, session: session,
		value:    wire.ApplicationInstance{Instance: id, Interfaces: interfaces, Contexts: contexts, ExpiresUnixMs: deadline.UnixMilli()},
		deadline: deadline, agentAdmission: agentAdmission, process: process, hasProcess: hasProcess,
		announcer: announcer, leaseSpan: leaseSpan, hold: hold,
	}
	d.wakePresenceDeadlineLocked()
	// Removing a presence context ends its inbox in this same edit. A later
	// re-addition cannot revive the earlier native ownership or status revision.
	d.expireNativeInboxesLocked()
	if p.Instance == "" {
		d.recordStartLocked(ctx, p.Application, session, id, v)
	}
	// Native inbox removal above signals the mailbox. A presence heartbeat
	// alone does not change inbox ownership or a message's admission. A new
	// presence or a changed context set does change start and wake decisions.
	d.notifyDirectoryLocked()
	if p.Instance == "" || !slices.Equal(previousContexts, contexts) {
		d.recheckMessageReceiverLocked(p.Application)
	}
	return wire.ApplicationChange{Outcome: wire.ApplicationOutcomeApplied, Instance: id}
}

func activationResult(outcome wire.ApplicationActivationOutcome, reason string) wire.ApplicationActivationResult {
	return wire.ApplicationActivationResult{Outcome: outcome, Reason: reason}
}

func (d *applicationDirectory) readyInstanceLocked(application string, readiness wire.ApplicationInterface, session string) string {
	d.expireLocked()
	for _, lease := range d.instances {
		if lease.application != application || lease.session != session {
			continue
		}
		for _, offered := range lease.value.Interfaces {
			if offered == readiness {
				return lease.value.Instance
			}
		}
	}
	return ""
}

func (d *applicationDirectory) completeActivationLocked(application string, attempt *applicationActivationAttempt, result wire.ApplicationActivationResult, retain bool) {
	if d.attempts[application] != attempt || attempt.completed {
		return
	}
	attempt.result, attempt.completed = result, true
	if retain {
		attempt.expires = d.now().Add(activationRetention(attempt.readinessMs))
	} else {
		delete(d.attempts, application)
	}
	close(attempt.done)
}

func (d *applicationDirectory) finishActivation(application string, attempt *applicationActivationAttempt, result wire.ApplicationActivationResult, retain bool) {
	d.mu.Lock()
	defer d.unlock()
	d.completeActivationLocked(application, attempt, result, retain)
}

type legacyActivationImage struct {
	source   applicationV3Source
	revision string
}

var errLegacyActivationImage = errors.New("program_unverified")

// The directory lock belongs to the caller. Use the same shared descriptors
// CAS as readKeptBox, and decode into disposable state: this read
// does not project the Registry or move malformed files.
func (d *applicationDirectory) withLegacyActivationImageLocked(ctx context.Context, descriptor wire.ApplicationDescriptor, use func(legacyActivationImage)) error {
	if d.v3 == nil {
		return errLegacyActivationImage
	}
	path := filepath.Join(d.dir, "descriptors.json")
	release, err := rawcas.LockContext(ctx, path, true)
	if err != nil {
		return err
	}
	defer release()
	raw, err := rawcas.ReadLimitContext(ctx, path, d.store.MaxBytes)
	if err != nil {
		return err
	}
	legacy, err := decodeLegacyApplications(raw)
	if err != nil || !reflect.DeepEqual(legacy[descriptor.Name], descriptor) {
		return errLegacyActivationImage
	}
	view := applicationV3Registrations{dir: d.v3.dir}
	index, err := rawcas.ReadLimitContext(ctx, filepath.Join(view.dir, "index.json"), applicationV3IndexLimit)
	if err != nil {
		return err
	}
	entries, err := view.readProgramIndex(ctx, index)
	if _, shadowed := entries[descriptor.Name]; err != nil || shadowed {
		return errLegacyActivationImage
	}
	program := descriptor.Program
	record, ok := view.programRecord(program)
	approval := view.programApprovals[program]
	source := view.programSources[program]
	if !ok || record.Revision == "" || record.State != registration.StateEnabled ||
		record.IdentityEvidence != registration.IdentityEvidenceProgram ||
		record.Verification == registration.VerificationChanged || record.Verification == registration.VerificationMissing ||
		approval.Pending || approval.Removing || source.Program != program || !source.valid() || source.ImageSHA256 == "" {
		return errLegacyActivationImage
	}
	use(legacyActivationImage{source: source, revision: record.Revision})
	return nil
}

func (d *applicationDirectory) openLegacyActivationImage(ctx context.Context, descriptor wire.ApplicationDescriptor) (legacyActivationImage, activationImageHold, error) {
	if !d.lockRead(ctx) {
		return legacyActivationImage{}, nil, ctx.Err()
	}
	var saved legacyActivationImage
	err := d.withLegacyActivationImageLocked(ctx, descriptor, func(image legacyActivationImage) { saved = image })
	d.mu.RUnlock()
	if err != nil {
		return saved, nil, err
	}
	open := d.programKeepImage
	if open == nil {
		open = recaptureProgramKeepImage
	}
	held, err := open(ctx, saved.source)
	return saved, held, err
}

func (d *applicationDirectory) runActivation(application string, descriptor wire.ApplicationDescriptor, attempt *applicationActivationAttempt) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(descriptor.Activation.ReadinessTimeoutMs)*time.Millisecond)
	defer cancel()
	type imageResult struct {
		saved legacyActivationImage
		held  activationImageHold
		err   error
	}
	inspected := make(chan imageResult)
	go func() {
		saved, held, err := d.openLegacyActivationImage(ctx, descriptor)
		select {
		case inspected <- imageResult{saved: saved, held: held, err: err}:
		case <-ctx.Done():
			if held != nil {
				_ = held.Close()
			}
		}
	}()
	refuseImage := activationResult(wire.ApplicationActivationOutcomeLaunchRefused, errLegacyActivationImage.Error())
	identityTimeout := activationResult(wire.ApplicationActivationOutcomeUnavailable, "identity_timeout")
	var proof imageResult
	select {
	case proof = <-inspected:
	case <-ctx.Done():
		// Inspection has no side effect, but retaining this terminal attempt
		// bounds both retry pressure and blocked inspection goroutines.
		d.finishActivation(application, attempt, identityTimeout, true)
		return
	}
	defer func() {
		if proof.held != nil {
			_ = proof.held.Close()
		}
	}()
	if ctx.Err() != nil {
		d.finishActivation(application, attempt, identityTimeout, true)
		return
	}
	if proof.err != nil || proof.held == nil {
		d.finishActivation(application, attempt, refuseImage, false)
		return
	}
	if !d.lock(ctx) {
		d.finishActivation(application, attempt, identityTimeout, true)
		return
	}
	if d.attempts[application] != attempt || attempt.completed || d.generations[application] != attempt.generation {
		d.unlock()
		return
	}
	launched := make(chan error, 1)
	err := d.withLegacyActivationImageLocked(ctx, descriptor, func(current legacyActivationImage) {
		if ctx.Err() != nil || current != proof.saved {
			return
		}
		// Issue while this generation and the saved image are current. The
		// platform call owns the hold until it returns, without waiting on
		// the directory or Registry lock.
		held := proof.held
		proof.held = nil
		go func() {
			err := d.launchRegisteredRecipe(ctx, descriptor, func(ctx context.Context) error {
				if held.Recheck(ctx) != nil {
					return errLegacyActivationImage
				}
				return nil
			})
			_ = held.Close()
			launched <- err
		}()
	})
	if err != nil || proof.held != nil {
		if ctx.Err() != nil {
			d.completeActivationLocked(application, attempt, identityTimeout, true)
		} else {
			d.completeActivationLocked(application, attempt, refuseImage, false)
		}
		d.unlock()
		return
	}
	d.unlock()
	select {
	case err := <-launched:
		if errors.Is(err, errLegacyActivationImage) {
			d.finishActivation(application, attempt, refuseImage, false)
			return
		}
		if err != nil {
			d.finishActivation(application, attempt, activationResult(wire.ApplicationActivationOutcomeLaunchRefused, "launch"), false)
			return
		}
	case <-ctx.Done():
		// The platform may still complete the issued start. Retain uncertainty
		// and never signal a process whose ownership remains with the user.
		d.finishActivation(application, attempt, activationResult(wire.ApplicationActivationOutcomeUnavailable, "launch_timeout"), true)
		return
	}
	for {
		d.mu.Lock()
		if d.attempts[application] != attempt || attempt.completed || d.generations[application] != attempt.generation {
			d.unlock()
			return
		}
		if instance := d.readyInstanceLocked(application, descriptor.Activation.Readiness, attempt.session); instance != "" {
			d.unlock()
			d.finishActivation(application, attempt, wire.ApplicationActivationResult{Outcome: wire.ApplicationActivationOutcomeReady, Instance: instance, Started: true}, false)
			return
		}
		changed := d.changed
		d.unlock()
		select {
		case <-changed:
		case <-ctx.Done():
			result := activationResult(wire.ApplicationActivationOutcomeNotReady, "readiness_timeout")
			result.Started = true
			// A successful process start with no verified presence has an unknown
			// lifetime. Retain this terminal attempt to prevent a later request
			// from silently starting a duplicate process.
			d.finishActivation(application, attempt, result, true)
			return
		}
	}
}

func (d *applicationDirectory) activate(ctx context.Context, s rights.Subject, application string) wire.ApplicationActivationResult {
	return d.activateInSession(ctx, s, "test", application)
}

func (d *applicationDirectory) activateInSession(ctx context.Context, s rights.Subject, session, application string) wire.ApplicationActivationResult {
	if !providerName.MatchString(application) {
		return activationResult(wire.ApplicationActivationOutcomeInvalid, "application")
	}
	if session == "" {
		return activationResult(wire.ApplicationActivationOutcomeForbidden, "session")
	}
	if out := d.authorized(ctx, s, ActionApplicationActivate, "app:"+application); out != wire.ApplicationOutcomeApplied {
		if out == wire.ApplicationOutcomeForbidden {
			return activationResult(wire.ApplicationActivationOutcomeForbidden, "")
		}
		return activationResult(wire.ApplicationActivationOutcomeUnavailable, "")
	}
	if !d.lock(ctx) {
		return activationResult(wire.ApplicationActivationOutcomeUnavailable, "")
	}
	if d.v3 != nil {
		if e, ok := d.v3.entries[application]; ok && e.servesApplication(application) {
			d.unlock()
			return activationResult(wire.ApplicationActivationOutcomeDisabled, "applications_v3")
		}
	}
	descriptor, exists := d.descriptors[application]
	if !exists {
		d.unlock()
		return activationResult(wire.ApplicationActivationOutcomeUnknown, "")
	}
	if descriptor.Activation == nil {
		d.unlock()
		return activationResult(wire.ApplicationActivationOutcomeDisabled, "")
	}
	d.expireAttemptsLocked()
	attempt := d.attempts[application]
	if attempt != nil && attempt.session != session {
		d.unlock()
		return activationResult(wire.ApplicationActivationOutcomeForbidden, "session")
	}
	if attempt != nil && attempt.generation != d.generations[application] {
		d.unlock()
		select {
		case <-ctx.Done():
			return activationResult(wire.ApplicationActivationOutcomeUnavailable, "cancelled")
		case <-attempt.done:
			return attempt.result
		}
	}
	if instance := d.readyInstanceLocked(application, descriptor.Activation.Readiness, session); instance != "" {
		if attempt := d.attempts[application]; attempt != nil && attempt.completed {
			delete(d.attempts, application)
		}
		d.unlock()
		return wire.ApplicationActivationResult{Outcome: wire.ApplicationActivationOutcomeReady, Instance: instance}
	}
	attempt = d.attempts[application]
	if attempt == nil {
		if len(d.attempts) >= 64 {
			d.unlock()
			return activationResult(wire.ApplicationActivationOutcomeUnavailable, "capacity")
		}
		attempt = &applicationActivationAttempt{done: make(chan struct{}), generation: d.generations[application], session: session, readinessMs: descriptor.Activation.ReadinessTimeoutMs}
		d.attempts[application] = attempt
		go d.runActivation(application, descriptor, attempt)
	}
	d.unlock()
	select {
	case <-ctx.Done():
		return activationResult(wire.ApplicationActivationOutcomeUnavailable, "cancelled")
	case <-attempt.done:
		return attempt.result
	}
}
func (d *applicationDirectory) withdraw(ctx context.Context, s rights.Subject, name, id string) wire.ApplicationChange {
	return d.withdrawInSession(ctx, s, "test", name, id)
}

func (d *applicationDirectory) withdrawInSession(ctx context.Context, s rights.Subject, session, name, id string) wire.ApplicationChange {
	if !providerName.MatchString(name) || id == "" || len(id) > 128 {
		return appChange(wire.ApplicationOutcomeInvalid, "instance")
	}
	if session == "" {
		return appChange(wire.ApplicationOutcomeForbidden, "")
	}
	if out := d.authorized(ctx, s, ActionApplicationAnnounce, "app:"+name); out != wire.ApplicationOutcomeApplied {
		return appChange(out, "")
	}
	if !d.lock(ctx) {
		return appChange(wire.ApplicationOutcomeUnavailable, "")
	}
	defer d.unlock()
	d.expireLocked()
	l, ok := d.instances[id]
	if !ok {
		return appChange(wire.ApplicationOutcomeStale, "")
	}
	if l.application != name || l.owner.Account != s.Account || !samePrograms(l.owner.Program, s.Program) || l.session != session {
		return appChange(wire.ApplicationOutcomeForbidden, "")
	}
	d.recordPresenceEndLocked(l, applicationPresenceWithdrawn)
	d.removeInstanceLocked(id)
	d.expireNativeInboxesLocked()
	d.notifyDirectoryLocked()
	d.recheckMessageReceiverLocked(l.application)
	return appChange(wire.ApplicationOutcomeApplied, "")
}

func (d *applicationDirectory) snapshot(ctx context.Context, s rights.Subject) (wire.ApplicationPage, <-chan struct{}, time.Time) {
	if !d.lock(ctx) {
		return wire.ApplicationPage{Outcome: wire.ApplicationOutcomeUnavailable, Applications: []wire.ApplicationEntry{}}, nil, time.Time{}
	}
	defer d.unlock()
	asOf := d.now()
	d.expireLockedAt(asOf)
	out := wire.ApplicationPage{Outcome: wire.ApplicationOutcomePage, Applications: []wire.ApplicationEntry{}}
	if ctx.Err() != nil {
		out.Outcome = wire.ApplicationOutcomeUnavailable
		return out, d.changed, time.Time{}
	}
	if s.Account != d.owner || s.Program == "" {
		out.Outcome = wire.ApplicationOutcomeForbidden
		return out, d.changed, time.Time{}
	}
	var expiry time.Time
	var heldExpiries heldApplicationExpiries
	for name, v := range d.descriptors {
		permission := d.authorized(ctx, s, ActionApplicationRead, "app:"+name)
		if permission == wire.ApplicationOutcomeUnavailable {
			return wire.ApplicationPage{Outcome: permission, Applications: []wire.ApplicationEntry{}}, d.changed, time.Time{}
		}
		if permission != wire.ApplicationOutcomeApplied {
			continue
		}
		mark, unconfirmed := d.unconfirmed[name]
		unconfirmed = unconfirmed && mark.genericPending()
		if d.v3 != nil {
			if e, ok := d.v3.entries[name]; ok {
				unconfirmed = e.State == "pending" || e.State == "removing"
			}
		}
		entry := wire.ApplicationEntry{Scope: wire.ScopeLocal, Descriptor: v, Instances: []wire.ApplicationInstance{}, SelfRegistered: unconfirmed}
		for _, l := range d.instances {
			if l.application == name {
				copy := l.value
				copy.Interfaces = append([]wire.ApplicationInterface{}, copy.Interfaces...)
				copy.Contexts = append([]wire.ApplicationContext{}, copy.Contexts...)
				entry.Instances = append(entry.Instances, copy)
				if l.hold == nil {
					expiry = earlierApplicationDeadline(expiry, l.deadline)
				} else {
					heldExpiries = heldExpiries.with(l, asOf)
				}
			}
		}
		sort.Slice(entry.Instances, func(i, j int) bool { return entry.Instances[i].Instance < entry.Instances[j].Instance })
		out.Applications = append(out.Applications, entry)
	}
	if ctx.Err() != nil {
		return wire.ApplicationPage{Outcome: wire.ApplicationOutcomeUnavailable, Applications: []wire.ApplicationEntry{}}, d.changed, time.Time{}
	}
	sort.Slice(out.Applications, func(i, j int) bool { return out.Applications[i].Descriptor.Name < out.Applications[j].Descriptor.Name })
	//unchecked: raw only feeds a size guard and a change-cursor hash below, never a returned payload; its wire.ApplicationEntry fields are plain marshalable data
	raw, _ := json.Marshal(struct {
		Epoch, Account, Program string
		Entries                 []wire.ApplicationEntry
	}{d.epoch, s.Account, s.Program, out.Applications})
	if len(raw) > 900*1024 {
		return wire.ApplicationPage{Outcome: wire.ApplicationOutcomeUnavailable, Applications: []wire.ApplicationEntry{}}, d.changed, time.Time{}
	}
	sum := sha256.Sum256(raw)
	out.Cursor = d.epoch + "." + hex.EncodeToString(sum[:])
	for i := range out.Applications {
		heldExpiries.apply(out.Applications[i].Instances)
	}
	return out, d.changed, expiry
}

func earlierApplicationDeadline(a, b time.Time) time.Time {
	if a.IsZero() || !b.IsZero() && b.Before(a) {
		return b
	}
	return a
}

func applicationObserveDeadline(ctx context.Context, wait time.Duration, expiry time.Time) time.Time {
	if _, parked := watch.ParkedWaitBudget(ctx, wait); parked {
		return expiry
	}
	return earlierApplicationDeadline(expiry, time.Now().Add(watch.MaxWait))
}

func (d *applicationDirectory) observe(ctx context.Context, s rights.Subject, cursor string, waitMS int64) wire.ApplicationPage {
	if len(cursor) > 128 || waitMS < 0 || waitMS > 30000 {
		return wire.ApplicationPage{Outcome: wire.ApplicationOutcomeInvalid, Applications: []wire.ApplicationEntry{}}
	}
	var page wire.ApplicationPage
	var expiry time.Time
	wait := time.Duration(waitMS) * time.Millisecond
	outcome, err := d.gate.Wait(ctx, wait, watch.Probe{
		Read: func() (bool, error) {
			var next time.Time
			page, _, next = d.snapshot(ctx, s)
			expiry = applicationObserveDeadline(ctx, wait, next)
			if page.Outcome == wire.ApplicationOutcomePage && cursor != "" && !strings.HasPrefix(cursor, d.epoch+".") {
				page.Outcome = wire.ApplicationOutcomeStale
			}
			return page.Outcome != wire.ApplicationOutcomePage || page.Cursor != cursor, nil
		},
		// The snapshot decides the caller's permission on every read, so the
		// read is its own recheck.
		Recheck: func() error { return nil },
		// A timed presence expiring changes this page by itself (WATCH-H1).
		Deadline: func() time.Time { return expiry },
	})
	if err != nil || outcome == watch.Busy || outcome == watch.Failed {
		return wire.ApplicationPage{Outcome: wire.ApplicationOutcomeUnavailable, Applications: []wire.ApplicationEntry{}}
	}
	return page
}
