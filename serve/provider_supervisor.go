package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/openabstractions/abstraction-facade/go-core/crashoutput"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	"github.com/openabstractions/abstraction-identity/remote"
	router "github.com/openabstractions/abstraction-router/go"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
)

// storageInventorySource is the storage contract a declared inventory source
// serves.
const storageInventorySource = "abstraction.storage/inventory-source@1"

// The Windows Job and its joined provider owner share this stop budget.
const providerForceTimeout = 5 * time.Second

// providerTiming bounds supervision: how often a provider is probed while it
// is not ready and once it is, the first and largest restart backoff, and how
// long a child must stay up for its backoff to reset.
type providerTiming struct {
	probeWaiting, probeReady time.Duration
	backoffFirst, backoffMax time.Duration
	stable                   time.Duration
	probeBudget              time.Duration
	// inventoryBudget bounds one inventory-source call. A source reads whole
	// stores by stat, which takes longer than a readiness probe.
	inventoryBudget time.Duration
	// firstReading bounds a start for a first model reading; zero takes
	// router.SurveyBound.
	firstReading time.Duration
	// startFailures is how many launches in a row may end before the child
	// first reads ready; the supervisor then stops relaunching it
	// (providerStartFailure). Zero takes defaultStartFailures.
	startFailures int
	// startRetry is how long a stopped provider refuses requests at once;
	// the first request after it launches the program once more. Zero takes
	// defaultStartRetry.
	startRetry time.Duration
	// after starts the supervisor's wait between attempts; nil uses a timer.
	after func(time.Duration) <-chan time.Time
}

var defaultProviderTiming = providerTiming{probeWaiting: 200 * time.Millisecond, probeReady: 2 * time.Second,
	backoffFirst: 250 * time.Millisecond, backoffMax: 30 * time.Second, stable: time.Minute, probeBudget: 2 * time.Second,
	inventoryBudget: 60 * time.Second, startFailures: defaultStartFailures, startRetry: defaultStartRetry}

// providerSupervisor runs one declaration: it attaches to the provider, or
// launches it as a child on first activation and restarts it with backoff
// after it exits, and probes its readiness with abstraction.facade/endpoint@2
// Describe through a connection bound to the declared program, or over mutual
// TLS for a remote runtime.
type providerSupervisor struct {
	p *runtimeProviders
	// readingOnly is set while run launches the provider once for its
	// first model reading. Only run's goroutine writes it, under mu; other
	// goroutines read it under mu.
	readingOnly bool
	// firstRead asks run for another first reading.
	firstRead chan struct{}
	// readingRetryAt is when a first-reading start may begin again after
	// one that kept no reading, and readingSpacing the spacing that set it;
	// both under mu.
	readingRetryAt time.Time
	readingSpacing time.Duration
	file           providerFile
	// current is the current registration of file's binding when a field
	// bindingID leaves out has changed since the supervisor was made (its
	// provider facet with its recipes, or its registration key); nil while
	// file is current. A launch check and a successor read launchFile.
	current     atomic.Pointer[providerFile]
	endpoint    string
	endpointErr error

	mu sync.Mutex
	// stuckCause is the cause of the last unverified launch check and
	// stuckLogged whether its log line is written; both under mu.
	stuckCause  string
	stuckLogged bool
	readiness   wire.DeclarationReadiness
	why         string
	restarts    int64
	child       providerChild
	childServer atomic.Pointer[providerChildServer]
	// leaf is the running child's runtime leaf; nil without one.
	leaf         atomic.Pointer[providerLeaf]
	childExitErr error
	configImage  activationImageHold
	configSource applicationV3Source
	// launchedSource is the registered image the running child was started
	// from; zero when no saved image was checked at its start.
	launchedSource applicationV3Source
	// passAskedFor is the replaced file state of the running child's
	// program for which an installation pass was last asked.
	passAskedFor string
	described    []wire.ServiceState
	// describedRead closes when a description is next recorded; nil until a
	// stored-text read waits for one.
	describedRead        chan struct{}
	endpointDescription  []byte
	accepted             []string
	attachedReadiness    *attachedInventoryReadiness
	attachedWatchChanged chan struct{}
	attachedWatchFailed  bool
	started              bool
	activation           *providerActivation
	activationGeneration uint64 // changes when this launch can no longer become ready

	wanted     chan struct{}
	followWake chan struct{} // a request or a new ready reading takes up a follow its engine paused
	followOpen atomic.Int32  // the model follow's kept sessions with the provider now open
	wantedOnce sync.Once
	stop       chan struct{}
	stopOnce   sync.Once
	done       chan struct{}

	// limit is why this platform cannot run the declared program
	// (nativeProviderLimit), read when the supervisor is made; "" where it can.
	limit string
	// launchEndpoint is the running launch's handoff endpoint under a
	// runtime on Mach services (ID-M7), guarded by mu. endpoint stays the
	// stable address callers hold.
	launchEndpoint string
	// refused is enginePackageByPathReason for an engine package served by
	// path on a runtime that serves none (architect rulings 48.4 and 48a.2),
	// nil otherwise, read when the supervisor is made. Such a provider is
	// never launched. A launch that finds its program moved into a package
	// folder since reads refused for that launch alone (launch).
	refused atomic.Pointer[string]
	// haltBlocked records that the declaration s replaced could not be
	// halted, so s does not start.
	haltBlocked atomic.Bool
	// missing records that the declared program image was gone at its last
	// reading (recheckProgram); guarded by mu.
	missing bool
	// imageWhy fences a Windows persisted-image provider while its file and
	// registration are being checked. It is read with the presence state.
	imageWhy            string
	imageActivationWait bool
	// imageChecked is set once recheckSavedProvider has read the saved
	// image the first time; until then a call that finds no host waits for
	// that check (awaitProjection).
	imageChecked atomic.Bool
	// failedStarts counts launches in a row that ended before the child read
	// ready; stopped is the time the supervisor stopped relaunching after
	// too many, zero while it relaunches; retry wakes a stopped supervisor
	// for one more launch. failedStarts and stopped are guarded by mu.
	failedStarts int
	stopped      time.Time
	retry        chan struct{}
	// lentTo are the borrowers the running residency child was launched
	// with (residencyBorrowersNow); nil for every other provider. Guarded
	// by mu.
	lentTo []string
	// relaunching marks residency's child stopped to start again with a
	// new borrower set: its exit is no failure and waits no backoff.
	relaunching bool
}

// providerActivation retains the first launch outcome for its callers. The
// supervisor guards it with mu and publishes changes through the provider watch.
// Its pointer also identifies the launch whose current readiness a caller can use.
type providerActivation struct {
	completedAt time.Time
	failure     string
}

// Wait reports a process exit code separately from a failed containment
// observation. An observation failure must not be treated as a restartable exit.
type providerChild interface {
	PID() int
	Stop() error
	Wait() (int, error)
}

// providerChildServer is an immutable observation of this supervisor's own
// child. The liveness read stays with that child's held process handle.
type providerChildServer struct {
	process identity.Process
	alive   func() (bool, error)
}

func windowsStartedProvider(d providerDeclaration) bool {
	return windowsLocalProviderProgram(d) && d.Activation == wire.ActivationOnDemand.String()
}

func (s *providerSupervisor) liveServerChild() *providerChildServer {
	select {
	case <-s.stop:
		return nil
	default:
	}
	child := s.childServer.Load()
	if child == nil {
		return nil
	}
	if alive, err := child.alive(); err != nil || !alive || s.childServer.Load() != child {
		return nil
	}
	select {
	case <-s.stop:
		return nil
	default:
		return child
	}
}

// launchFile is the registration a new process of this supervisor starts
// from: file with the launch fields of its binding's current registration.
func (s *providerSupervisor) launchFile() providerFile {
	if f := s.current.Load(); f != nil {
		return *f
	}
	return s.file
}

// followLaunchFields takes the launch fields of next, a registration with
// the binding of s, and names the fields that differed. A running child
// keeps the process it has; its next start reads them.
func (s *providerSupervisor) followLaunchFields(next providerFile) []string {
	differ := s.launchFile().launchFieldsDiffer(next)
	if len(differ) > 0 {
		s.current.Store(&next)
	}
	return differ
}

// noteStuckCheck writes one log line when a launch check ends unverified
// for the same cause on a second pass in a row, and nothing more while the
// cause stays. A pass that passes, or ends for another cause, starts over.
func (s *providerSupervisor) noteStuckCheck(why, detail string) {
	cause := ""
	if why == programUnverifiedReason {
		cause = detail
	}
	s.mu.Lock()
	again := cause != "" && cause == s.stuckCause && !s.stuckLogged
	if cause != s.stuckCause {
		s.stuckCause, s.stuckLogged = cause, false
	}
	if again {
		s.stuckLogged = true
	}
	s.mu.Unlock()
	if again {
		slog.Warn("provider: the program check cannot end", "provider", s.file.Declaration.Name, "reason", why, "cause", cause)
	}
}

func newProviderSupervisor(p *runtimeProviders, f providerFile) *providerSupervisor {
	s := &providerSupervisor{p: p, file: f, wanted: make(chan struct{}), followWake: make(chan struct{}, 1), firstRead: make(chan struct{}, 1), stop: make(chan struct{}), done: make(chan struct{}), retry: make(chan struct{}, 1)}
	if !f.Declaration.remote() {
		s.endpoint, s.endpointErr = p.supervisedEndpoint(f.Declaration, f.Generation)
	}
	s.readiness = wire.DeclarationReadinessIdle
	if f.Declaration.Activation != wire.ActivationOnDemand.String() {
		s.readiness, s.why = wire.DeclarationReadinessUnreachable, notProbedYet
	}
	// A native provider on a platform that runs none (macOS in 0.4.0) reads
	// not_ready with the platform's reason from the start, and run never
	// launches or probes it.
	limit := nativeProviderLimit
	if p != nil {
		limit = p.nativeLimit
	}
	if !f.Declaration.remote() && !f.Declaration.host() && limit != "" {
		s.limit = limit
		s.readiness, s.why = wire.DeclarationReadinessNotReady, s.unavailableReason()
	}
	if s.endpointErr != nil {
		s.readiness, s.why = wire.DeclarationReadinessNotReady, s.unavailableReason()
	}
	if p.refusesByPath(f.Declaration) {
		why := enginePackageByPathReason
		s.refused.Store(&why)
		s.readiness, s.why = wire.DeclarationReadinessRefused, why
	}
	if checksSavedProviderImage(f) && s.unavailableReason() == "" {
		s.imageWhy = programUnverifiedReason
	}
	s.recheckProgram()
	return s
}

// refusesByPath reports whether this runtime refuses d as an engine package
// served by path, and reports why when a folder could not be read. A
// serve-package line is one whatever folder it names: an installed package
// root's own provider is the only package served with standing. Nil providers are a runtime other than engine
// check's.
func (p *runtimeProviders) refusesByPath(d providerDeclaration) bool {
	if p != nil && p.packagesByPath {
		return false
	}
	// An installed package root's own provider, by the name its declaration
	// gives, with an image that passes the standing check, is no package
	// served by path.
	if p != nil && !d.servesPackageByPath() && p.installedPackageProvider(d) {
		return false
	}
	// Its serve-package line that serves its own root is none either.
	if p != nil && d.servesPackageByPath() && p.ownRootLine(d) {
		return false
	}
	byPath, err := d.byPathPackage()
	if byPath {
		p.reportByPath(d.Name, err)
	}
	return byPath
}

// reportByPath reports the error that made a declaration read as an engine
// package's; nil reports nothing.
func (p *runtimeProviders) reportByPath(name string, err error) {
	if err != nil && p != nil && p.report != nil {
		p.report(fmt.Errorf("provider %s is refused as an engine package served by path: %w", name, err))
	}
}

// refusal is the reason this runtime refuses the declaration, or "".
func (s *providerSupervisor) refusal() string {
	if why := s.refused.Load(); why != nil {
		return *why
	}
	return ""
}

// unavailableReason is the reason every reading and mediated call of a
// declaration this platform cannot run carries, or "".
func (s *providerSupervisor) unavailableReason() string {
	if why := s.refusal(); why != "" {
		return why
	}
	if s.endpointErr != nil {
		return "endpoint: " + s.endpointErr.Error()
	}
	if s.limit == "" {
		return ""
	}
	return "platform:" + s.limit
}

// supervisedEndpoint gives tokenized runtime-launched providers one stable
// address within their account and state directory. Attach-only and legacy
// no-token declarations retain the address their program already chooses.
func (p *runtimeProviders) supervisedEndpoint(d providerDeclaration, generation string) (string, error) {
	endpointFor := providerEndpointPath
	if p != nil && p.endpointFor != nil {
		endpointFor = p.endpointFor
	}

	if d.Activation != wire.ActivationOnDemand.String() || !slices.Contains(d.Arguments, providerEndpointToken) || p.dir == "" {
		return endpointFor(d.Endpoint)
	}
	// The state folder is keyed by its file identity, so every spelling that
	// reaches it names one endpoint; a folder that cannot be read keys by its
	// cleaned path.
	dir, sid := filepath.Clean(p.dir), p.principal.SID
	if fileKey, err := identity.FileKey(dir); err == nil {
		dir = "file:" + fileKey
	}
	// Each generation has its own endpoint: a successor serves while the
	// program it replaces finishes its open calls.
	key := strings.Join([]string{"provider-child-endpoint-v1", dir, p.principal.Kind, sid, strconv.Itoa(p.principal.UID), d.Name, d.Endpoint}, "\x00")
	if generation != "" {
		key += "\x00" + generation
	}
	sum := sha256.Sum256([]byte(key))
	return endpointFor("provider-" + hex.EncodeToString(sum[:16]))
}

// state is the declaration and the supervisor's reading of it.
func (s *providerSupervisor) state() wire.DeclarationState {
	s.mu.Lock()
	defer s.mu.Unlock()
	described := slices.Clone(s.described)
	if described == nil {
		described = []wire.ServiceState{}
	}
	readiness, why := s.readiness, s.why
	if s.missing {
		readiness, why = wire.DeclarationReadinessNotReady, programMissingReason
	} else if s.imageWhy != "" && s.child == nil {
		readiness, why = wire.DeclarationReadinessNotReady, s.imageWhy
	}
	return wire.DeclarationState{Declaration: s.file.Declaration.wire(), DeclaredBy: s.file.DeclaredBy, DeclaredUnixMs: s.file.DeclaredAt,
		Role: s.file.Declaration.role(), Readiness: readiness, Why: why, Restarts: s.restarts, Described: described, Accepted: slices.Clone(s.accepted)}
}

// set records a reading and tells the watchers when it changed.
func (s *providerSupervisor) set(readiness wire.DeclarationReadiness, why string) {
	s.mu.Lock()
	changed := s.setLocked(readiness, why)
	s.mu.Unlock()
	if changed {
		s.p.notify("provider supervisor reading changed")
	}
}

// setLocked records a reading and its activation outcome under s.mu and
// reports whether watchers should hear of it.
func (s *providerSupervisor) setLocked(readiness wire.DeclarationReadiness, why string) bool {
	changed := s.readiness != readiness || s.why != why
	s.readiness, s.why = readiness, why
	switch readiness {
	case wire.DeclarationReadinessReady:
		changed = s.finishActivationLocked("") || changed
	case wire.DeclarationReadinessRestarting, wire.DeclarationReadinessNotReady, wire.DeclarationReadinessRefused:
		if changed {
			s.activationGeneration++
		}
		changed = s.finishActivationLocked(s.activationFailureLocked()) || changed
	case wire.DeclarationReadinessUnreachable:
		if s.childExitErr != nil {
			if changed {
				s.activationGeneration++
			}
			changed = s.finishActivationLocked(s.readiness.String()) || changed
		}
	}
	return changed
}

func (s *providerSupervisor) finishActivationLocked(reason string) bool {
	if s.activation == nil {
		return false
	}
	first := s.activation.completedAt.IsZero()
	if first {
		s.activation.completedAt = time.Now()
		s.activation.failure = reason
	}
	if reason != "" {
		// A later failure retires readiness without changing the saved outcome.
		s.activation = nil
	}
	return first || reason != ""
}

func (s *providerSupervisor) activationFailureLocked() string {
	switch s.why {
	case programMissingReason, programUnverifiedReason, enginePackageByPathReason:
		return s.why
	}
	if s.readiness == wire.DeclarationReadinessNotReady {
		if !s.stopped.IsZero() && strings.HasPrefix(s.why, startFailedPrefix) {
			return startFailedPrefix + s.file.Declaration.Name
		}
		for _, contract := range s.file.Declaration.Contracts {
			reason, matched := strings.CutPrefix(s.why, "contract:"+contract+":")
			if !matched {
				continue
			}
			switch reason {
			case "absent", "warming", "engine:loading", "unavailable":
				return s.why
			}
		}
	}
	if s.readiness == wire.DeclarationReadinessRestarting {
		return "provider:closed"
	}
	return s.readiness.String()
}

func (s *providerSupervisor) activationState(wait *providerActivation, deadline time.Time, callerErr error) (*providerActivation, bool, string) {
	return s.activationStateFor(wait, deadline, callerErr, nil)
}

func (s *providerSupervisor) activationStateFor(wait *providerActivation, deadline time.Time, callerErr error, generation *uint64) (*providerActivation, bool, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if callerErr == context.Canceled {
		return nil, false, "caller"
	}
	if generation != nil && *generation != s.activationGeneration {
		return nil, false, "invalid"
	}
	expired := callerErr == context.DeadlineExceeded || !deadline.IsZero() && !time.Now().Before(deadline)
	if wait != nil && !wait.completedAt.IsZero() {
		if !deadline.IsZero() && !wait.completedAt.Before(deadline) {
			return nil, false, s.activatingReason()
		}
		if wait.failure != "" {
			return nil, false, wait.failure
		}
		if wait != s.activation || s.readiness != wire.DeclarationReadinessReady {
			return nil, false, "provider:closed"
		}
		if expired {
			return nil, false, "caller"
		}
	} else if expired {
		if wait == nil && s.readiness == wire.DeclarationReadinessReady {
			return nil, false, "caller"
		}
		return nil, false, s.activatingReason()
	}
	if s.missing {
		return nil, false, programMissingReason
	}
	if checksSavedProviderImage(s.file) && s.child == nil && s.imageWhy != "" {
		return nil, false, s.imageWhy
	}
	if s.readiness == wire.DeclarationReadinessReady {
		return nil, true, ""
	}
	// Durable work treats this word as terminal. Reserve it for the
	// supervisor's actual stopped state, not an individual launch outcome.
	if !s.stopped.IsZero() && time.Since(s.stopped) < s.startRetryAfter() {
		return nil, false, startFailedPrefix + s.file.Declaration.Name
	}
	if s.childExitErr != nil {
		return nil, false, wire.DeclarationReadinessUnreachable.String()
	}
	// An elapsed start-failure hold belongs to an earlier launch. The next
	// caller may join the retry allowed by the existing supervisor policy.
	if (s.readiness == wire.DeclarationReadinessNotReady || s.readiness == wire.DeclarationReadinessRefused) &&
		!strings.HasPrefix(s.why, startFailedPrefix) {
		return nil, false, s.activationFailureLocked()
	}
	if s.file.Declaration.Activation != wire.ActivationOnDemand.String() {
		if deadline.IsZero() {
			return nil, false, wire.DeclarationReadinessNotReady.String()
		}
		return nil, false, ""
	}
	if wait == nil {
		if s.activation == nil {
			s.activation = &providerActivation{}
		}
		wait = s.activation
	}
	return wait, false, ""
}

// activate asks for an on-demand provider; it never blocks. A provider
// stopped after failed starts launches once more when its retry time has
// passed (providerStartFailure).
func (s *providerSupervisor) activate() {
	s.wantedOnce.Do(func() { close(s.wanted) })
	s.mu.Lock()
	retryImage := s.imageActivationWait && s.imageWhy == "" && !s.missing
	s.mu.Unlock()
	if retryImage {
		select {
		case s.retry <- struct{}{}:
		default:
		}
	}
	s.retryStopped()
}

// ready reports whether the supervisor currently reads the provider ready.
func (s *providerSupervisor) ready() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.readiness == wire.DeclarationReadinessReady && !s.missing
}

// listPending reports whether s's model list is still coming: its engine is
// starting or restarting after an update. A stopped, failed or missing
// engine has no list coming.
func (s *providerSupervisor) listPending() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.missing || !s.stopped.IsZero() {
		return false
	}
	return s.readiness == wire.DeclarationReadinessStarting || s.readiness == wire.DeclarationReadinessRestarting
}

// notProbedYet is the reason of an always-on provider before its first probe.
const notProbedYet = "not probed yet"

// inventoryPending reports whether a read of s as an inventory source is
// still coming: it is starting or restarting, or it is always-on and not
// probed yet. A stopped, failed or missing source has no read coming.
func (s *providerSupervisor) inventoryPending() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.missing || !s.stopped.IsZero() {
		return false
	}
	switch s.readiness {
	case wire.DeclarationReadinessStarting, wire.DeclarationReadinessRestarting:
		return true
	case wire.DeclarationReadinessUnreachable:
		return s.why == notProbedYet
	}
	return false
}

// activatingReason is the unavailable reason a mediated call reads when it
// reached its deadline while waiting for an on-demand provider's readiness.
func (s *providerSupervisor) activatingReason() string {
	return "activating:" + s.file.Declaration.Name
}

// start begins supervision once.
func (s *providerSupervisor) start() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.started {
		return
	}
	select {
	case <-s.stop:
		return
	default:
	}
	s.started = true
	// The runtime is the only reader of an inventory source, and it wants one
	// as soon as it serves. A loan@1 lender is wanted as soon as the runtime
	// serves too: its borrowers dial it directly, since the lender duplicates
	// handles into the process bound to the call, and no runtime route ever
	// carries loan@1 to start it on demand (FAC-R8; KIT-MR15).
	if slices.Contains(s.file.Declaration.Contracts, storageInventorySource) || slices.Contains(s.file.Declaration.Contracts, storageLoan) {
		s.wantedOnce.Do(func() { close(s.wanted) })
	}
	go s.run()
}

// halt stops supervision and joins its observation of any launched child.
func (s *providerSupervisor) halt() error {
	var requested time.Time
	s.stopOnce.Do(func() {
		requested = time.Now()
		close(s.stop)
	})
	s.mu.Lock()
	started := s.started
	s.mu.Unlock()
	if !started {
		return nil
	}
	if runtime.GOOS == "windows" && !requested.IsZero() && s.p != nil && s.p.report != nil {
		// The first stop owner can report an overdue observation. The
		// supervisor still joins Wait and retains custody on timer expiry.
		timer := time.NewTimer(time.Until(requested.Add(providerForceTimeout)))
		select {
		case <-s.done:
			timer.Stop()
		case <-timer.C:
			s.mu.Lock()
			held := s.child != nil && s.childExitErr == nil
			s.mu.Unlock()
			if held {
				s.p.report(fmt.Errorf("provider %s: tree exit still unconfirmed after %s", s.file.Declaration.Name, providerForceTimeout))
			}
		}
	}
	<-s.done
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.child == nil {
		return nil
	}
	if s.childExitErr != nil {
		return fmt.Errorf("provider %s: %w", s.file.Declaration.Name, s.childExitErr)
	}
	return fmt.Errorf("provider %s: exit-unconfirmed", s.file.Declaration.Name)
}

// pid is the running child's process id, or 0.
func (s *providerSupervisor) pid() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.child == nil {
		return 0
	}
	return s.child.PID()
}

func (s *providerSupervisor) wait(d time.Duration) bool {
	var fired <-chan time.Time
	if s.p.timing.after != nil {
		fired = s.p.timing.after(d)
	} else {
		t := time.NewTimer(d)
		defer t.Stop()
		fired = t.C
	}
	select {
	case <-s.stop:
		return false
	case <-fired:
		return true
	}
}

func (s *providerSupervisor) run() {
	defer close(s.done)
	if why := s.unavailableReason(); why != "" {
		// Said once per supervisor; nothing is launched, probed or retried.
		if s.p.report != nil {
			s.p.report(fmt.Errorf("provider %s: %s", s.file.Declaration.Name, why))
		}
		return
	}
	if s.file.Declaration.Activation != wire.ActivationOnDemand.String() {
		s.attach()
		return
	}
	for waiting := true; waiting; {
		if s.wantsFirstReading() && s.firstReadingDue() {
			// Started once to be read, then stopped; requests start it again.
			// A start that keeps no reading spaces the next one, so the
			// surveys its own readiness changes cause cannot restart it.
			s.setReadingOnly(true)
			s.launch(0)
			s.setReadingOnly(false)
			if s.wantsFirstReading() {
				s.firstReadingMissed()
			}
		}
		select {
		case <-s.wanted:
			waiting = false
		case <-s.firstRead:
		case <-s.stop:
			return
		}
	}
	if !s.awaitLender() {
		return
	}
	backoff := s.p.timing.backoffFirst
	for launches := 0; ; {
		up := time.Now()
		more, ready := s.launch(launches)
		if !more {
			if !s.waitForImageActivation() {
				return
			}
			continue
		}
		if s.takeRelaunch() {
			continue
		}
		launches++
		if time.Since(up) >= s.p.timing.stable {
			backoff = s.p.timing.backoffFirst
		}
		if s.countStart(ready) {
			// Stopped after failed starts: nothing relaunches the program
			// until a request after the retry time, a new declaration or a
			// runtime restart.
			select {
			case <-s.retry:
				backoff = s.p.timing.backoffFirst
				continue
			case <-s.stop:
				return
			}
		}
		if !s.wait(backoff) {
			return
		}
		backoff = min(backoff*2, s.p.timing.backoffMax)
	}
}

// relaunchPlanned reports a child stopped to start again at once.
func (s *providerSupervisor) relaunchPlanned() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.relaunching
}

// takeRelaunch reports and clears a planned relaunch.
func (s *providerSupervisor) takeRelaunch() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	planned := s.relaunching
	s.relaunching = false
	return planned
}

func (s *providerSupervisor) waitForImageActivation() bool {
	s.mu.Lock()
	waiting := s.imageActivationWait
	s.mu.Unlock()
	if !waiting {
		return false
	}
	select {
	case <-s.stop:
		return false
	case <-s.retry:
		s.mu.Lock()
		s.imageActivationWait = false
		s.mu.Unlock()
		return true
	}
}

// arguments substitutes the same local endpoint address used for probing and
// mediation. The declaration stores a short name; leaf listeners need the
// platform-qualified pipe or socket path.
func (s *providerSupervisor) arguments() []string {
	endpoint := s.endpoint
	s.mu.Lock()
	if s.launchEndpoint != "" {
		endpoint = s.launchEndpoint
	}
	s.mu.Unlock()
	out := slices.Clone(s.file.Declaration.Arguments)
	for i, a := range out {
		if a == providerEndpointToken {
			out[i] = endpoint
		}
	}
	if s.file.Declaration.Name == residencyName && s.p != nil && slices.Contains(s.file.Declaration.Contracts, storageLoan) {
		borrowers := s.p.residencyBorrowersNow(out)
		out = residencyWithConfigs(residencyLaunchArguments(out, borrowers), s.p.residencySourceConfigs())
		s.mu.Lock()
		s.lentTo = append([]string{}, borrowers...)
		s.mu.Unlock()
	}
	return s.withRuntimeProgram(out)
}

// withRuntimeProgram is an installed package provider's launch words with
// the runtime's own program named after the command word: a package root
// in the account's folder lies apart from the runtime, so the provider
// learns from the runtime which program it serves. A line that names a
// runtime program already, and every other provider, launch as declared.
func (s *providerSupervisor) withRuntimeProgram(args []string) []string {
	d := s.file.Declaration
	if len(args) == 0 || slices.ContainsFunc(args, func(a string) bool {
		return a == argRuntimeProgram || strings.HasPrefix(a, argRuntimeProgram+"=")
	}) || s.p == nil || !s.p.installedPackageProvider(d) {
		return args
	}
	self, err := os.Executable()
	if err != nil {
		return args
	}
	return slices.Concat(args[:1], []string{argRuntimeProgram, identity.CanonicalProgramPath(self)}, args[1:])
}

// launch runs one child until it exits (more) or supervision stops (not
// more). everReady reports whether the child read ready while it ran.
func (s *providerSupervisor) launch(launches int) (more, everReady bool) {
	if s.unavailableReason() != "" {
		return false, false
	}
	d := s.file.Declaration
	followCtx, stopFollow := context.WithCancel(context.Background())
	defer stopFollow()
	following := false
	// A program or folder moved into an engine package's folder since the
	// declaration was read is that package's too (architect ruling 48a.2).
	// The launch reads refused and counts as a failed start; each later
	// launch reads the folders again, so a program moved back out, or a
	// stray oa-engine.json removed, launches once more.
	if s.p.refusesByPath(d) {
		s.set(wire.DeclarationReadinessRefused, enginePackageByPathReason)
		return true, false
	}
	var configImage activationImageHold
	var configSource applicationV3Source
	if s.p.registrationDirectory != nil {
		if directory := s.p.registrationDirectory(); directory != nil {
			var err error
			configImage, configSource, err = directory.providerConfigLaunchImage(context.Background(), s.file)
			if err != nil {
				if checksSavedProviderImage(s.file) {
					s.blockImageActivation(programUnverifiedReason)
				} else {
					s.set(wire.DeclarationReadinessNotReady, "config-image:"+err.Error())
				}
				return false, false
			}
		}
	}
	// Transfer the hold to the child only after launch. Failed launches close
	// it here; an unconfirmed child exit retains it with process custody.
	transferred := false
	defer func() {
		if !transferred && configImage != nil {
			_ = configImage.Close()
		}
	}()
	s.p.mu.Lock()
	record := s.p.outputRecord
	s.p.mu.Unlock()
	launch := newProviderLaunch(d.Name, d.Program)
	output, err := openProviderOutput(launch, record)
	if err != nil {
		s.set(wire.DeclarationReadinessRestarting, "launch:"+err.Error())
		return true, false
	}
	env := s.p.providerChildEnvironmentFor(d.Name)
	listCtx, listDone := context.WithTimeout(context.Background(), providerRegistrationReadBudget)
	env = append(env, s.p.storeLists.launchEnvironment(listCtx, d)...)
	listDone()
	// The provider's crash output is a private file passed as an inherited
	// handle; the variable carries the handle's value (rulings 2026-11-23, 6).
	crash := &crashLaunch{}
	crashOutput, crashValue, err := s.p.providerCrashOutput(crash)
	if err != nil {
		if s.p.report != nil {
			s.p.report(fmt.Errorf("provider %s keeps no crash output this launch: %w", d.Name, err))
		}
	} else if crashOutput != nil {
		defer crashOutput.Close()
		env = append(env, crashoutput.CrashOutputVariable+"="+crashValue)
	}
	// The provider's runtime leaf (architect ruling 2026-11-28, engines off
	// TCP, point H). A launch whose leaf cannot be made starts without one;
	// its provider serves no designated runtime channel.
	leaf, leafErr := newProviderLeaf()
	if leafErr != nil {
		leaf = nil
		if s.p.report != nil {
			s.p.report(fmt.Errorf("provider %s starts without a runtime leaf: %w", d.Name, leafErr))
		}
	}
	defer func() {
		s.leaf.CompareAndSwap(leaf, nil)
		if err := leaf.close(); err != nil && s.p.report != nil {
			s.p.report(fmt.Errorf("provider %s runtime leaf: %w", d.Name, err))
		}
	}()
	// Under a runtime on Mach services each launch draws its own handoff id,
	// and only the child started under it may hand over an endpoint (ID-M7).
	handoff := ""
	if s.p.handoffRuntime != "" {
		endpoint, err := listen.DrawHandoff(s.endpoint, d.Program)
		if err != nil {
			s.set(wire.DeclarationReadinessRestarting, "launch:"+err.Error())
			return true, false
		}
		handoff = endpoint
		defer func() {
			s.mu.Lock()
			s.launchEndpoint = ""
			s.mu.Unlock()
			listen.ForgetHandoff(handoff)
		}()
		s.mu.Lock()
		s.launchEndpoint = handoff
		s.mu.Unlock()
	}
	// The launch words read the providers (residency's borrowers), so
	// they are made before the saved image's hold is taken.
	arguments := s.arguments()
	child, err, imageWhy := s.startWithSavedImage(context.Background(), func() (providerChild, error) {
		if launches > 0 {
			s.mu.Lock()
			s.restarts++
			s.mu.Unlock()
		}
		child, err := startProviderChild(d.Program, arguments, env, output.stdout, output.stderr, crash, leaf)
		if err == nil && handoff != "" {
			if handErr := listen.HandoffStarted(handoff, child.PID()); handErr != nil && s.p.report != nil {
				s.p.report(fmt.Errorf("provider %s handoff: %w", d.Name, handErr))
			}
		}
		var job identity.TreeContains
		if err == nil {
			job = leafJob(child)
		}
		if handErr := leaf.started(job); handErr != nil && s.p.report != nil {
			s.p.report(fmt.Errorf("provider %s runtime leaf: %w", d.Name, handErr))
		}
		if err == nil {
			if leaf != nil {
				s.leaf.Store(leaf)
			}
			s.mu.Lock()
			s.child = child
			s.configImage, s.configSource = configImage, configSource
			s.imageWhy = ""
			transferred = true
			if windowsStartedProvider(d) {
				s.childServer.Store(providerChildIdentity(child))
			}
			s.mu.Unlock()
		}
		return child, err
	})
	crash.close()
	output.started()
	if imageWhy != "" {
		s.blockImageActivation(imageWhy)
		return false, false
	}
	if err != nil {
		// A program removed since the last reading is skipped by the router
		// from now on; the launch keeps its backoff and finds it if restored.
		if s.recheckProgram() {
			s.p.notify("provider program rechecked")
		}
		s.set(wire.DeclarationReadinessRestarting, "launch:"+err.Error())
		return true, false
	}
	launch.pid.Store(int64(child.PID()))
	s.recheckProgram()
	s.set(wire.DeclarationReadinessStarting, "launched")
	type childExit struct {
		code int
		err  error
	}
	exited := make(chan childExit, 1)
	go func() {
		if handoff != "" {
			// The handoff entry goes while the exited child still holds its
			// pid, so no later process under that pid can hand off (ID-M7).
			awaitChildExit(child.PID())
			listen.ForgetHandoff(handoff)
		}
		code, err := child.Wait()
		exited <- childExit{code, err}
	}()
	confirmed := false
	defer func() { s.finishConfigChild(confirmed) }()
	ready := false
	readBound := s.p.timing.firstReading
	if readBound <= 0 {
		readBound = router.SurveyBound
	}
	readBy := time.Now().Add(readBound)
	for {
		interval := s.p.timing.probeWaiting
		if ready {
			interval = s.p.timing.probeReady
		}
		t := time.NewTimer(interval)
		var tick <-chan time.Time = t.C
		if ready && s.parksReadyChild() {
			// A ready inventory child waits on its process handle and stop.
			t.Stop()
			tick = nil
		}
		select {
		case <-s.stop:
			t.Stop()
			stopErr := child.Stop()
			outcome := <-exited
			if outcome.err != nil {
				s.noteUnconfirmedChildExit("stop-unconfirmed", errors.Join(stopErr, outcome.err))
			} else {
				// Wait is the proof of exit. Stop can race a natural exit and
				// report that the process had already ended. The stop ends
				// once the launch's output is in its records.
				confirmed = true
				output.settle()
				s.p.providerCrashed(d.Program, crashOutput, child.PID(), outcome.code)
				s.set(wire.DeclarationReadinessIdle, "stopped")
			}
			return false, everReady
		case outcome := <-exited:
			t.Stop()
			if outcome.err != nil {
				s.noteUnconfirmedChildExit("exit-unconfirmed", outcome.err)
				return false, everReady
			}
			confirmed = true
			output.settle()
			s.p.providerCrashed(d.Program, crashOutput, child.PID(), outcome.code)
			why := "exited"
			if outcome.code != 0 {
				// A provider that fails says why on its output. The whole
				// output is in its records; the reason carries the last line
				// made safe (safeTail); the runtime's own log records the
				// exit status and the launch, never the line.
				status := fmt.Sprintf("exited:exit status %d", outcome.code)
				why = status
				if last := output.tail(); last != "" {
					why += ": " + last
				}
				if s.p.report != nil && !s.relaunchPlanned() {
					s.p.report(fmt.Errorf("provider %s %s; output launch %s", d.Name, status, launch.id))
				}
			}
			s.set(wire.DeclarationReadinessRestarting, why)
			return true, everReady
		case <-tick:
		}
		wasReady := ready
		ready = s.probeLaunched()
		if ready && !wasReady {
			s.wakeFollow()
		}
		everReady = everReady || ready
		if ready && !s.readingOnly && !following && s.p != nil && s.p.liveReadings != nil && d.liveModels() {
			following = true
			go s.followModels(followCtx)
		}
		if s.readingOnly && s.wantedNow() {
			// A request arrived during the reading-only start: the started
			// provider is handed over to it and keeps running.
			s.setReadingOnly(false)
			if ready {
				s.takeFirstReading()
			}
			continue
		}
		if !ready && s.readingOnly && time.Now().After(readBy) {
			stopErr := child.Stop()
			outcome := <-exited
			if s.p.report != nil {
				s.p.report(fmt.Errorf("provider %s: not ready for its first model reading within %s; stopped, the next survey starts it again", d.Name, readBound))
			}
			if outcome.err != nil {
				s.noteUnconfirmedChildExit("stop-unconfirmed", errors.Join(stopErr, outcome.err))
				return false, everReady
			}
			confirmed = true
			output.settle()
			s.set(wire.DeclarationReadinessIdle, "not read")
			return false, everReady
		}
		if ready && s.readingOnly {
			s.takeFirstReading()
			if !s.endReadingOnly() {
				s.setReadingOnly(false)
				continue
			}
			stopErr := child.Stop()
			outcome := <-exited
			if outcome.err != nil {
				s.noteUnconfirmedChildExit("stop-unconfirmed", errors.Join(stopErr, outcome.err))
				return false, everReady
			}
			confirmed = true
			output.settle()
			s.set(wire.DeclarationReadinessIdle, "read")
			return false, everReady
		}
	}
}

// setReadingOnly records whether the running start is for the first reading.
func (s *providerSupervisor) setReadingOnly(on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.readingOnly = on
}

// takeReady takes a ready provider for a request: a start made for the first
// reading becomes wanted and keeps running. It is false when the provider is
// no longer ready; the request then waits for the next start.
func (s *providerSupervisor) takeReady() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.readiness != wire.DeclarationReadinessReady {
		return false
	}
	if s.readingOnly {
		s.wantedOnce.Do(func() { close(s.wanted) })
	}
	return true
}

// endReadingOnly ends the readiness of a start made for the first reading. It
// is false when a request has taken the provider, which then keeps running.
func (s *providerSupervisor) endReadingOnly() bool {
	s.mu.Lock()
	if s.wantedNow() {
		s.mu.Unlock()
		return false
	}
	changed := s.setLocked(wire.DeclarationReadinessIdle, "read")
	s.mu.Unlock()
	if changed {
		s.p.notify("provider first reading ended")
	}
	return true
}

// wantedNow reports whether a request has asked for the provider.
func (s *providerSupervisor) wantedNow() bool {
	select {
	case <-s.wanted:
		return true
	default:
		return false
	}
}

func (s *providerSupervisor) noteUnconfirmedChildExit(disposition string, err error) {
	s.mu.Lock()
	s.childExitErr = fmt.Errorf("%s: %w", disposition, err)
	s.mu.Unlock()
	s.set(wire.DeclarationReadinessUnreachable, disposition+":"+err.Error())
}

// Failed containment observation retains both the owned child and its image.
// A confirmed Wait releases image custody after removing the live designation.
func (s *providerSupervisor) finishConfigChild(confirmed bool) {
	if !confirmed {
		return
	}
	s.mu.Lock()
	s.childServer.Store(nil)
	s.child = nil
	s.childExitErr = nil
	held := s.configImage
	s.configImage, s.configSource = nil, applicationV3Source{}
	s.mu.Unlock()
	if s.p != nil && s.file.Declaration.Name != residencyName {
		// A borrower's ended child can free residency to take a new set.
		go s.p.relaunchResidencyForBorrowers()
	}
	if held != nil {
		if err := held.Close(); err != nil && s.p != nil && s.p.report != nil {
			s.p.report(err)
		}
	}
}

// attach probes a provider something else runs until supervision stops.
// While the provider is not ready the wait doubles after each failed probe,
// from probeWaiting up to probeReady, so a provider that stays down costs one
// probe per probeReady and one that comes up is read ready within one
// probeReady. A ready reading resets the wait to probeWaiting. A declaration
// change replaces the supervisor, which starts at probeWaiting again.
func (s *providerSupervisor) attach() {
	defer s.joinAttachedReadiness()
	backoff := s.p.timing.probeWaiting
	for {
		readiness, why := s.probe()
		if !checksAttachedProviderImage(s.file) {
			s.set(readiness, why)
		}
		interval := s.p.timing.probeReady
		if readiness == wire.DeclarationReadinessReady {
			backoff = s.p.timing.probeWaiting
		} else {
			interval = min(backoff, s.p.timing.probeReady)
			backoff = min(backoff*2, s.p.timing.probeReady)
		}
		wait := s.wait
		if readiness == wire.DeclarationReadinessReady && s.canFollowAttachedReadiness() {
			wait = s.waitAttachedReadiness
		}
		if !wait(interval) {
			return
		}
	}
}

func (s *providerSupervisor) localFrameClient(budget time.Duration) listen.FrameClient {
	return listen.FrameClient{Endpoint: s.endpoint, Timeout: budget, MaxFrame: 8 << 20,
		Server: &listen.ServerExpectation{Principal: s.p.principal, Program: s.file.Declaration.Program}}
}

// transport is the connection a probe uses: the local endpoint requiring the
// declared program as the server, or the remote runtime over mutual TLS.
func (s *providerSupervisor) transport(ctx context.Context, budget time.Duration) (wire.EndpointTransport, error) {
	d := s.file.Declaration
	if !d.remote() {
		return s.leafOrEndpoint(ctx, s.localFrameClient(budget), budget), nil
	}
	address, err := remoteAddress(d.Endpoint)
	if err != nil {
		return nil, err
	}
	config, err := d.Remote.config()
	if err != nil {
		return nil, err
	}
	client, err := remote.Client(address, config, budget, 8<<20, s.p.remoteAdmit(s.file))
	if err != nil {
		return nil, err
	}
	return client.WithContext(ctx), nil
}

// readinessTransport captures one Windows child for the entire readiness probe.
func (s *providerSupervisor) readinessTransport(ctx context.Context) (wire.EndpointTransport, error) {
	d := s.file.Declaration
	if !windowsStartedProvider(d) {
		return s.transport(ctx, s.p.timing.probeBudget)
	}
	child := s.childServer.Load()
	var process identity.Process
	if child != nil {
		process = child.process
	}
	transport := s.leafOrEndpoint(ctx, listen.FrameClient{Endpoint: s.endpoint, Timeout: s.p.timing.probeBudget, MaxFrame: 8 << 20,
		Server: &listen.ServerExpectation{Principal: s.p.principal, Program: d.Program, Process: &process}}, s.p.timing.probeBudget)
	return &childReadinessTransport{supervisor: s, child: child, transport: transport}, nil
}

// leafOrEndpoint is named under ctx, raced against the running child's
// runtime leaf while the leaf is undecided (leafRace).
func (s *providerSupervisor) leafOrEndpoint(ctx context.Context, named listen.FrameClient, budget time.Duration) interface {
	ExchangeFrame([]byte) ([]byte, error)
	ExchangeFrameTimed([]byte, func(int64) ([]byte, error)) ([]byte, error)
} {
	if leaf := s.leaf.Load(); leaf != nil && leaf.where() == leafUnknown {
		return &leafRace{ctx: ctx, leaf: leaf, endpoint: s.endpoint, program: s.file.Declaration.Program, named: named, budget: budget}
	}
	return named.WithContext(ctx)
}

// The probe invokes its exchanges in order. A lost proof ends the attempt,
// including any follow-up Describe and the existing endpoint fallback.
type childReadinessTransport struct {
	supervisor *providerSupervisor
	child      *providerChildServer
	transport  interface {
		ExchangeFrameTimed([]byte, func(int64) ([]byte, error)) ([]byte, error)
	}
	refused bool
}

func (t *childReadinessTransport) ExchangeFrame(frame []byte) ([]byte, error) {
	return t.ExchangeFrameTimed(frame, nil)
}

func (t *childReadinessTransport) ExchangeFrameTimed(frame []byte, timed func(int64) ([]byte, error)) ([]byte, error) {
	if t.refused || t.child == nil || t.child != t.supervisor.liveServerChild() {
		t.refused = true
		return nil, listen.ErrServerUntrusted
	}
	return t.transport.ExchangeFrameTimed(frame, timed)
}

func (s *providerSupervisor) probeLaunched() bool {
	record := s.recordEndpoint
	fenced := windowsStartedProvider(s.file.Declaration)
	var child *providerChildServer
	var reading *providerEndpointReading
	observationFailed := false
	if fenced {
		child = s.childServer.Load()
		record = func(ctx context.Context, services []wire.ServiceState, stores []string, observation *registration.Description) {
			prepared, failed := s.prepareChildEndpointReading(ctx, child, services, stores, observation)
			observationFailed = observationFailed || failed
			reading = prepared
		}
	}
	readiness, why := s.probeWithRecord(record)
	switch readiness {
	case wire.DeclarationReadinessReady, wire.DeclarationReadinessRefused, wire.DeclarationReadinessNotReady:
	default:
		// A launched child that does not answer yet is still starting.
		readiness = wire.DeclarationReadinessStarting
	}
	if fenced {
		return s.publishChildReadiness(child, readiness, why, reading, observationFailed)
	}
	s.set(readiness, why)
	return readiness == wire.DeclarationReadinessReady
}

func (s *providerSupervisor) prepareChildEndpointReading(ctx context.Context, child *providerChildServer, services []wire.ServiceState, stores []string, observation *registration.Description) (reading *providerEndpointReading, failed bool) {
	if child == nil || child != s.liveServerChild() {
		return nil, true
	}
	prepared := s.prepareEndpointReading(ctx, services, stores, observation)
	return &prepared, false
}

func (s *providerSupervisor) publishChildReadiness(child *providerChildServer, readiness wire.DeclarationReadiness, why string, reading *providerEndpointReading, observationFailed bool) bool {
	p := s.p
	name := s.file.Declaration.Name
	// Retiring or replacing this supervisor and publishing its reading share
	// the provider fence. Neither the probe nor the store decisions hold it.
	p.mu.Lock()
	if p.closingLocked() || p.retiring[name] != nil || p.supervisors[name] != s {
		p.mu.Unlock()
		return false
	}
	s.mu.Lock()
	if s.childServer.Load() != child {
		s.mu.Unlock()
		p.mu.Unlock()
		return false
	}
	select {
	case <-s.stop:
		s.mu.Unlock()
		p.mu.Unlock()
		return false
	default:
	}
	// An unavailable observation invalidates this entire attempt. A later
	// liveness check cannot make the discarded response current again.
	if observationFailed || child == nil || child != s.liveServerChild() {
		// A child that exited during the probe publishes nothing here: the
		// launch loop reads its exit next and publishes that outcome, which
		// is the one its waiters read.
		if child != nil {
			if alive, err := child.alive(); err == nil && !alive {
				s.mu.Unlock()
				p.mu.Unlock()
				return false
			}
		}
		readiness, why, reading = wire.DeclarationReadinessRefused, "program:"+listen.ErrServerUntrusted.Error(), &providerEndpointReading{}
	}
	changed := false
	if reading != nil {
		changed = s.setEndpointReadingLocked(*reading)
	}
	changed = s.setLocked(readiness, why) || changed
	s.mu.Unlock()
	p.mu.Unlock()
	if changed {
		p.notify("provider endpoint probe changed")
	}
	return readiness == wire.DeclarationReadinessReady
}

// probe calls endpoint@2 Describe, with bounded endpoint@1 compatibility, and
// reads every declared contract from it.
// An inventory source is then described through its own contract, whose
// stores the runtime accepts.
func (s *providerSupervisor) probe() (wire.DeclarationReadiness, string) {
	return s.probeWithRecord(s.recordEndpoint)
}

func (s *providerSupervisor) probeWithRecord(record func(context.Context, []wire.ServiceState, []string, *registration.Description)) (wire.DeclarationReadiness, string) {
	checkedAttach := checksAttachedProviderImage(s.file)
	if why := s.unavailableReason(); why != "" {
		if checkedAttach {
			return s.refuseAttachedProbe(why)
		}
		return wire.DeclarationReadinessNotReady, why
	}
	ctx, cancel := context.WithTimeout(context.Background(), s.p.timing.probeBudget)
	defer cancel()
	if checkedAttach {
		return s.probeAttached(ctx)
	}
	return s.probeEndpoint(ctx, record)
}

func (s *providerSupervisor) probeAttached(ctx context.Context) (wire.DeclarationReadiness, string) {
	proof, why := s.openAttachedImage(ctx)
	if why != "" {
		return s.refuseAttachedProbe(why)
	}
	defer proof.image.Close()
	var reading providerEndpointReading
	readiness, why := s.probeEndpoint(ctx, func(ctx context.Context, services []wire.ServiceState, stores []string, observation *registration.Description) {
		reading = s.prepareEndpointReading(ctx, services, stores, observation)
	})
	changed := false
	if refused := s.checkHeldProviderImage(ctx, proof, true, func() {
		changed = s.setAttachedProbe(readiness, why, "", reading)
	}); refused != "" {
		return s.refuseAttachedProbe(refused)
	}
	if changed {
		s.p.notify("provider attached probe changed")
	}
	return readiness, why
}

func (s *providerSupervisor) refuseAttachedProbe(why string) (wire.DeclarationReadiness, string) {
	if s.setAttachedProbe(wire.DeclarationReadinessNotReady, why, why, providerEndpointReading{}) {
		s.p.notify("provider attached probe refused")
	}
	return wire.DeclarationReadinessNotReady, why
}

func (s *providerSupervisor) setAttachedProbe(readiness wire.DeclarationReadiness, why, imageWhy string, reading providerEndpointReading) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	changed := s.setEndpointReadingLocked(reading) || s.readiness != readiness || s.why != why || s.imageWhy != imageWhy
	s.readiness, s.why, s.imageWhy = readiness, why, imageWhy
	return changed
}

func (s *providerSupervisor) probeEndpoint(ctx context.Context, record func(context.Context, []wire.ServiceState, []string, *registration.Description)) (wire.DeclarationReadiness, string) {
	transport, err := s.readinessTransport(ctx)
	if err != nil {
		record(ctx, nil, nil, nil)
		return wire.DeclarationReadinessUnreachable, "remote:" + err.Error()
	}
	return s.probeEndpointOn(ctx, transport, record)
}

func (s *providerSupervisor) probeEndpointOn(ctx context.Context, transport wire.EndpointTransport, record func(context.Context, []wire.ServiceState, []string, *registration.Description)) (wire.DeclarationReadiness, string) {
	d := s.file.Declaration
	_, owned := transport.(*childReadinessTransport)
	description, observation, err := providerDescribeEndpoint(transport)
	var refusal *wire.ServiceError
	var endpointRefusal *registration.ServiceError
	switch {
	case errors.Is(err, listen.ErrServerUntrusted):
		if owned {
			observation = nil
		}
		record(ctx, nil, nil, observation)
		return wire.DeclarationReadinessRefused, "program:" + err.Error()
	case errors.As(err, &refusal):
		record(ctx, nil, nil, observation)
		return wire.DeclarationReadinessUnreachable, "describe:" + string(refusal.Code)
	case errors.As(err, &endpointRefusal):
		record(ctx, nil, nil, observation)
		return wire.DeclarationReadinessUnreachable, "describe:" + string(endpointRefusal.Code)
	case err != nil:
		record(ctx, nil, nil, observation)
		return wire.DeclarationReadinessUnreachable, "describe:" + err.Error()
	case observation != nil && observation.Outcome != registration.DescriptionOutcomeDescribed && !providerEndpointCompatibilityAbsent(observation):
		record(ctx, nil, nil, observation)
		return wire.DeclarationReadinessUnreachable, "describe:" + observation.Outcome.String()
	case description.Outcome != wire.DescriptionOutcomeDescribed:
		record(ctx, nil, nil, observation)
		return wire.DeclarationReadinessUnreachable, "describe:" + description.Outcome.String()
	}
	for _, contract := range d.Contracts {
		i := slices.IndexFunc(description.Services, func(state wire.ServiceState) bool { return state.Contract == contract })
		if i < 0 {
			record(ctx, description.Services, nil, observation)
			return wire.DeclarationReadinessNotReady, "contract:" + contract + ":absent"
		}
		if state := description.Services[i]; state.Readiness != wire.ServiceReadinessReady {
			record(ctx, description.Services, nil, observation)
			return wire.DeclarationReadinessNotReady, "contract:" + contract + ":" + state.Why
		}
	}
	var stores []string
	if slices.Contains(d.Contracts, storageInventorySource) {
		source, err := content.NewInventorySourceClient(transport).Describe()
		if owned && errors.Is(err, listen.ErrServerUntrusted) {
			record(ctx, nil, nil, nil)
			return wire.DeclarationReadinessRefused, "program:" + err.Error()
		}
		if err == nil && source.Outcome != content.SourceDescriptionOutcomeDescribed {
			err = errors.New("described " + source.Outcome.String())
		}
		if err != nil {
			record(ctx, description.Services, nil, observation)
			return wire.DeclarationReadinessNotReady, "contract:" + storageInventorySource + ":" + err.Error()
		}
		for _, store := range source.Stores {
			stores = append(stores, store.Name)
		}
	}
	record(ctx, description.Services, stores, observation)
	return wire.DeclarationReadinessReady, ""
}

// record keeps the described services and accepts the described stores.
func (s *providerSupervisor) record(ctx context.Context, services []wire.ServiceState, stores []string) {
	s.recordEndpoint(ctx, services, stores, nil)
}

// awaitsStart reports whether s is an on-demand provider that is not
// running yet and can start: its program is present, its image is not
// refused (an image still awaiting review can start), and the declaration it
// replaced was halted.
func (s *providerSupervisor) awaitsStart() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.readiness != wire.DeclarationReadinessIdle || s.missing || s.haltBlocked.Load() {
		return false
	}
	return s.imageWhy == "" || s.imageWhy == programUnverifiedReason
}
