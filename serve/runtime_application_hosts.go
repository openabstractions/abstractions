package main

import (
	"context"
	"errors"
	"log/slog"
	"net/url"
	"runtime"
	"slices"
	"strconv"
	"sync"
	"time"

	legacy "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	applications "github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	wire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	"github.com/openabstractions/abstraction-provider-kit/go/enginehttp"
	rightspolicy "github.com/openabstractions/abstraction-rights/go"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	router "github.com/openabstractions/abstraction-router/go"
	watch "github.com/openabstractions/abstraction-watch/go"
)

func localHostPlatformRefusal() string {
	switch runtime.GOOS {
	case "darwin":
		return "Local inference servers on macOS can't be checked yet."
	case "linux":
		return "Local inference servers on Linux can't be checked yet."
	default:
		return ""
	}
}

type keptEngineApplication struct {
	name, revision, generation, epoch string
	source                            applicationV3Source
}

type applicationEngineJob interface {
	contains(identity.Process) error
	Close() error
}

// A report belongs to one kept app and one authenticated connection. Its
// source and binding never come from the caller's request.
type applicationLocalHost struct {
	owner      keptEngineApplication
	account    string
	directory  *applicationDirectory
	file       providerFile
	connection <-chan struct{}
	retired    chan struct{}
	jobValue   int64
	// caller is the declaring process when it is the listener itself.
	caller identity.Process
	// declarer is the rights subject announce was decided for; its later
	// rechecks decide for the same subject.
	declarer rights.Subject
	// peer is the peer bound to the declaring call; later rechecks decide
	// with it while the connection stays open.
	peer *identity.Peer

	mu     sync.Mutex
	job    applicationEngineJob
	closed bool
}

func (h *applicationLocalHost) live() bool {
	select {
	case <-h.connection:
		return false
	case <-h.retired:
		return false
	default:
		return true
	}
}

func (h *applicationLocalHost) close() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return nil
	}
	h.closed = true
	close(h.retired)
	if h.job != nil {
		return h.job.Close()
	}
	return nil
}

type applicationLocalHosts struct {
	mu    sync.Mutex
	hosts map[string]*applicationLocalHost
	// seq counts each app's declaration changes for ObserveLocalHost
	// cursors; epoch names this runtime's counters.
	seq   map[string]uint64
	epoch string
	gate  *watch.Gate
}

// observation returns the cursor epoch and the waiter readers share.
func (s *applicationLocalHosts) observation() (string, *watch.Gate) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.initLocked()
	return s.epoch, s.gate
}

func (s *applicationLocalHosts) initLocked() {
	if s.gate == nil {
		s.gate = watch.NewGate(watch.DefaultWaiters)
		s.seq = make(map[string]uint64)
		s.epoch, _ = applicationToken()
		if s.epoch == "" {
			s.epoch = "0"
		}
	}
}

// changedLocked advances name's counter and wakes every reader.
func (s *applicationLocalHosts) changedLocked(name string) {
	s.initLocked()
	s.seq[name]++
	s.gate.Advance()
}

// read returns name's change counter and its current declaration.
func (s *applicationLocalHosts) read(name string) (uint64, *applicationLocalHost) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.initLocked()
	return s.seq[name], s.hosts[name]
}

func (s *applicationLocalHosts) replace(h *applicationLocalHost) *applicationLocalHost {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.hosts == nil {
		s.hosts = make(map[string]*applicationLocalHost)
	}
	prior := s.hosts[h.owner.name]
	s.hosts[h.owner.name] = h
	s.changedLocked(h.owner.name)
	if host := h.file.Declaration.Host; host != nil {
		if _, err := router.NewLocal(host.Kind, host.Base); err != nil {
			// The declaration stays readable and builds no route.
			slog.Info("application host builds no route", "app", h.owner.name, "kind", host.Kind, "error", err.Error())
		}
	}
	return prior
}

// withdraw reports whether the caller should notify the declaration watchers.
func (s *applicationLocalHosts) withdraw(h *applicationLocalHost) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.hosts[h.owner.name] != h {
		return false
	}
	refreshDeferred := h.directory.hostBindingOwner.Load().recordApplicationHostLoss()
	delete(s.hosts, h.owner.name)
	s.changedLocked(h.owner.name)
	return !refreshDeferred
}

func (s *applicationLocalHosts) current(name string) *applicationLocalHost {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hosts[name]
}

func (s *applicationLocalHosts) files() []providerFile {
	s.mu.Lock()
	defer s.mu.Unlock()
	files := make([]providerFile, 0, len(s.hosts))
	for _, h := range s.hosts {
		// The router lists only a server whose kind it builds; others stay
		// declared and readable.
		if _, err := router.NewLocal(h.file.Declaration.Host.Kind, h.file.Declaration.Host.Base); err != nil {
			continue
		}
		if h.live() {
			file := h.file
			file.applicationHost = h
			files = append(files, file)
		}
	}
	return files
}

// keptEngineOwner derives the app and the exact kept generation and epoch
// from its independently captured caller program: the one kept, enabled
// registration whose program is the caller.
func (d *applicationDirectory) keptEngineOwner(ctx context.Context, program string) (keptEngineApplication, <-chan struct{}, error) {
	if !d.lock(ctx) {
		return keptEngineApplication{}, nil, ctx.Err()
	}
	defer d.unlock()
	return d.keptEngineOwnerLocked(ctx, program)
}

func (d *applicationDirectory) keptEngineOwnerLocked(ctx context.Context, program string) (keptEngineApplication, <-chan struct{}, error) {
	var owner keptEngineApplication
	if d.v3 == nil || program == "" {
		return owner, d.changed, identity.ErrNotProven
	}
	err := d.withRegistrationReadLocked(ctx, func(map[string]legacy.ApplicationDescriptor) error {
		marks, _, err := d.readSelfMarksAtDescriptorLocked(ctx)
		if err != nil {
			return err
		}
		names := make([]string, 0, len(d.v3.entries))
		for name := range d.v3.entries {
			names = append(names, name)
		}
		slices.Sort(names)
		for _, name := range names {
			entry, ok := d.v3.entries[name]
			file := d.v3.files[name]
			source := file.Source
			mark, marked := marks[name]
			if !ok || entry.State != "enabled" || marked && (mark.pendingOwnership() || mark.Removing) || !file.valid() ||
				!identity.SameSubjectProgram(source.Program, program) {
				continue
			}
			key := identity.NormalizeSubjectProgram(source.Program)
			record, ok := d.v3.programRecord(key)
			if !ok || record.Epoch == "" || record.State != registration.StateEnabled ||
				record.Verification == registration.VerificationMissing || record.Verification == registration.VerificationChanged ||
				record.IdentityEvidence != registration.IdentityEvidenceProgram || !identity.SameSubjectProgram(record.Spec.Program, source.Program) {
				continue
			}
			if owner.name != "" {
				return identity.ErrNotProven
			}
			owner = keptEngineApplication{name: name, revision: entry.Revision, generation: entry.FileRevision, epoch: record.Epoch, source: source}
		}
		if owner.name == "" {
			return identity.ErrNotProven
		}
		return nil
	})
	return owner, d.changed, err
}

func localApplicationHostEntry(name, kind, base string, profiles []string) (wire.HostEntry, error) {
	target, err := url.Parse(base)
	if err != nil || target.Scheme != "http" || target.Hostname() != "127.0.0.1" ||
		target.User != nil || target.Path != "" || target.RawQuery != "" || target.ForceQuery ||
		target.Fragment != "" || target.RawFragment != "" || target.Opaque != "" || target.String() != base {
		return wire.HostEntry{}, errors.New("invalid local engine address")
	}
	port, err := strconv.Atoi(target.Port())
	if err != nil || port < 1 || port > 65535 || target.Host != "127.0.0.1:"+strconv.Itoa(port) {
		return wire.HostEntry{}, errors.New("invalid local engine port")
	}
	if len(profiles) != 1 || profiles[0] != router.ProfileImage {
		return wire.HostEntry{}, errors.New("invalid local engine profiles")
	}
	return wire.HostEntry{Name: name, Kind: kind, Base: base, Profiles: slices.Clone(profiles)}, nil
}

func (d *applicationDirectory) declareApplicationLocalHost(ctx, lifetime context.Context, caller applicationV3Caller, connection <-chan struct{}, base string, profiles []string, job *int64, hostWire, modelsWire string) (applications.Outcome, string) {
	if !caller.valid(d.owner) || identity.ValidOneBoxSubject(caller.subject.Program) {
		return applications.OutcomeForbidden, "caller"
	}
	// A package family is a rights subject. The registration belongs to the
	// exact executable of the bound process within that package.
	program, err := caller.peer.Path.AtLeast(identity.ProofBound)
	if err != nil {
		return applications.OutcomeForbidden, "caller"
	}
	if why := localHostPlatformRefusal(); why != "" {
		return applications.OutcomeForbidden, why
	}
	if connection == nil {
		return applications.OutcomeForbidden, "caller"
	}
	owner, _, err := d.keptEngineOwner(ctx, program)
	if err != nil {
		return applications.OutcomeForbidden, "registration:kept"
	}
	if out := d.authorized(ctx, caller.subject, ActionApplicationAnnounce, "app:"+owner.name); out != legacy.ApplicationOutcomeApplied {
		return applications.OutcomeForbidden, "rights"
	}
	// The host's kind is named after the app. An empty wire means that
	// kind's wire from the catalogue; a named wire, with its models wire,
	// becomes the app's own kind. A kind the router cannot build leaves the
	// declaration readable with no route.
	kind := owner.name
	if hostWire != "" {
		router.DeclareHostKind(router.HostKind{Kind: kind, Title: kind, Wire: hostWire, ModelsWire: modelsWire})
	}
	entry, err := localApplicationHostEntry(owner.name, kind, base, profiles)
	if err != nil || job != nil && *job <= 0 {
		return applications.OutcomeInvalid, "host"
	}
	value := int64(0)
	if job != nil {
		value = *job
	}
	prior := d.localEngineHosts.current(owner.name)
	if prior != nil && prior.owner == owner && prior.connection == connection && prior.jobValue == value &&
		prior.file.Declaration.Host.Base == base && slices.Equal(prior.file.Declaration.resources("profile"), profiles) {
		if err := prior.observe(ctx); err == nil && prior.current() && caller.recheck() == nil {
			return applications.OutcomeApplied, ""
		}
	}
	generation, err := applicationToken()
	if err != nil {
		return applications.OutcomeUnavailable, "host"
	}
	host := &applicationLocalHost{
		owner: owner, account: d.owner, directory: d, connection: connection, retired: make(chan struct{}), jobValue: value, declarer: caller.subject, peer: rightspolicy.BoundPeer(ctx),
		file: providerFile{Version: providerFileVersion, Generation: generation, Declaration: hostDeclaration(entry),
			DeclaredBy: owner.name, DeclaredAt: d.clock().UnixMilli(), Source: declarationSourceProduct,
			ProductPresence: "verified", ProductProgram: owner.source.Program},
	}
	owned := false
	defer func() {
		if !owned {
			//unchecked: release of unpublished query-only job evidence
			host.close()
		}
	}()
	if job != nil {
		host.job, err = duplicateApplicationEngineJob(caller.peer, d.owner, value)
		if err != nil {
			return applications.OutcomeForbidden, "engine:unverified:" + owner.name
		}
	}
	if job == nil {
		if self, err := engineProcessOf(caller.peer, d.owner); err == nil && !self.StartTime.IsZero() {
			if listener, err := enginehttp.InspectListener(ctx, base); err == nil {
				if process, err := engineProcessOf(listener, d.owner); err == nil && process.PID == self.PID && process.StartTime.Equal(self.StartTime) {
					host.caller = self
				}
			}
		}
	}
	if err := host.observe(ctx); err != nil || !host.live() || caller.recheck() != nil {
		return applications.OutcomeForbidden, "engine:unverified:" + owner.name
	}
	if err := d.publishApplicationLocalHost(ctx, lifetime, host, caller.recheck); err != nil {
		return applications.OutcomeForbidden, "registration:kept"
	}
	owned = true
	return applications.OutcomeApplied, ""
}

// Keep the directory lock across the fresh read and the map replacement.
// A report prepared in an obsolete epoch must never replace a report from
// the kept epoch that superseded it. Job release and notification happen
// after the directory and store locks have both been released.
func (d *applicationDirectory) publishApplicationLocalHost(ctx, lifetime context.Context, host *applicationLocalHost, recheck func() error) error {
	ctx, finish := d.hostBindingOwner.Load().beginHostAuthorityEdit(ctx, "")
	if finish == nil {
		return errHostAdoptionActive
	}
	defer finish()
	if !d.lock(ctx) {
		return ctx.Err()
	}
	current, changed, err := d.keptEngineOwnerLocked(ctx, host.owner.source.Program)
	if err != nil || current != host.owner || ctx.Err() != nil || lifetime.Err() != nil || !host.live() || recheck() != nil {
		d.unlock()
		return errors.Join(identity.ErrNotProven, err)
	}
	previous, notify := d.localEngineHosts.replace(host), d.localEngineHostsChanged
	d.unlock()
	if previous != nil {
		//unchecked: release of the replaced query-only job evidence
		previous.close()
	}
	go host.watch(lifetime, changed, notify)
	if notify != nil {
		notify()
	}
	return nil
}

func (h *applicationLocalHost) prepareProof(ctx context.Context, peer *identity.Peer, eligible func() bool) (func() error, func(), error) {
	if !eligible() {
		return nil, nil, identity.ErrNotProven
	}
	held, err := h.directory.revalidateApplicationV3(ctx, fileid.Self, h.owner.name, h.owner.revision)
	if err != nil {
		return nil, nil, err
	}
	refuse := func(err error) (func() error, func(), error) {
		return nil, nil, errors.Join(err, held.Close())
	}
	if err := held.Recheck(ctx); err != nil {
		return refuse(err)
	}
	owner, changed, err := h.directory.keptEngineOwner(ctx, h.owner.source.Program)
	if err != nil || owner != h.owner {
		return refuse(errors.Join(identity.ErrNotProven, err))
	}
	process, err := engineProcessOf(peer, h.account)
	if err != nil {
		return refuse(err)
	}
	h.mu.Lock()
	hasJob := h.job != nil
	h.mu.Unlock()
	checkNative := func() error {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.closed || h.job == nil {
			return identity.ErrNotProven
		}
		return h.job.contains(process)
	}
	var releasePins func()
	if !hasJob && h.caller.PID != 0 {
		checkNative = func() error {
			if process.PID != h.caller.PID || process.StartTime.IsZero() || !process.StartTime.Equal(h.caller.StartTime) {
				return identity.ErrNotProven
			}
			return nil
		}
	} else if !hasJob {
		checkNative, releasePins, err = pinEngineDescent(ctx, peer, h.account, owner.source.Program)
		if err != nil {
			return refuse(err)
		}
	}
	release := func() {
		if releasePins != nil {
			releasePins()
		}
		//unchecked: release of the kept image hold after proof or dispatch
		held.Close()
	}
	check := func() error {
		if err := applicationEngineWriteFence(ctx, changed, eligible); err != nil {
			return err
		}
		if err := checkNative(); err != nil {
			return err
		}
		return applicationEngineWriteFence(ctx, changed, eligible)
	}
	return check, release, nil
}

// The final guard uses only the captured epoch notification and connection
// ownership. It does no file or registration I/O after native liveness.
func applicationEngineWriteFence(ctx context.Context, changed <-chan struct{}, eligible func() bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if changed == nil || !eligible() {
		return identity.ErrNotProven
	}
	select {
	case <-changed:
		return identity.ErrNotProven
	default:
		return nil
	}
}

func (h *applicationLocalHost) observe(ctx context.Context) error {
	peer, err := enginehttp.InspectListener(ctx, h.file.Declaration.Host.Base)
	if err != nil {
		return err
	}
	check, release, err := h.prepareProof(ctx, peer, h.live)
	if err != nil {
		return err
	}
	defer release()
	return check()
}

func (h *applicationLocalHost) current() bool {
	return h.directory.localEngineHosts.current(h.owner.name) == h && h.live()
}

// watch ends an offer when its physical connection or exact kept epoch ends.
// The store compares the offer pointer before deletion, so a late disconnect
// from an earlier connection cannot withdraw a replacement.
func (h *applicationLocalHost) watch(ctx context.Context, changed <-chan struct{}, notify func()) {
	defer func() {
		shouldNotify := h.directory.localEngineHosts.withdraw(h)
		//unchecked: release of a retired, query-only job handle
		h.close()
		if shouldNotify && notify != nil {
			notify()
		}
	}()
	// A change of rules rechecks the declarer's announce; its loss
	// withdraws the declaration.
	rules := make(chan struct{}, 1)
	if r := h.directory.connectRules; r != nil && r.policy != nil {
		stop := r.policy.OnChange(func() {
			select {
			case rules <- struct{}{}:
			default:
			}
		})
		defer stop()
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-h.connection:
			return
		case <-h.retired:
			return
		case <-rules:
			outcome := h.directory.authorized(rightspolicy.WithBoundPeer(ctx, h.peer), h.declarer, ActionApplicationAnnounce, "app:"+h.owner.name)
			if outcome != legacy.ApplicationOutcomeApplied {
				slog.Info("applications: declared local host withdrawn", "app", h.owner.name, "outcome", outcome.String())
				return
			}
		case <-changed:
			read, cancel := context.WithTimeout(ctx, 2*time.Second)
			owner, next, err := h.directory.keptEngineOwner(read, h.owner.source.Program)
			cancel()
			if err != nil || owner != h.owner {
				return
			}
			changed = next
		}
	}
}
