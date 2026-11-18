package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"sort"
	"sync"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	cas "github.com/openabstractions/abstraction-cas/go"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	applications "github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	identity "github.com/openabstractions/abstraction-identity"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstraction-rights/go/service/enforce"
)

type messagePartyAgent struct{ name, program string }
type messagePartyInput struct {
	path  string
	limit int64
	raw   []byte
}

// These immutable facts belong to applicationRoles, never a second store.
// Inputs are the bounded files the registration owner already admitted.
type messagePartyFacts struct {
	owner  string
	agents []messagePartyAgent
	inputs []messagePartyInput
	// names are the registrations whose enrollment was read.
	names []string
}

// Equality here preserves an identical immutable fact projection. Program
// identity is still decided by the shared matcher during authorization.
func (f *messagePartyFacts) same(other *messagePartyFacts) bool {
	if other == nil || f.owner != other.owner || !slices.Equal(f.agents, other.agents) || len(f.inputs) != len(other.inputs) {
		return false
	}
	for i, input := range f.inputs {
		if (input.raw == nil) != (other.inputs[i].raw == nil) || !bytes.Equal(input.raw, other.inputs[i].raw) {
			return false
		}
	}
	return true
}

// Only a successfully read input that differs from the prepared fact can
// permit a pinned edit to prepare again. Read and identity errors keep their
// own result.
const errOldMessageFacts = closedError("asks: messaging facts changed")

func (f *messagePartyFacts) current(ctx context.Context) error {
	if f == nil || len(f.inputs) < 3 || len(f.inputs) > 67 || len(f.agents) > 64 {
		return closedError("asks: messaging facts unavailable")
	}
	for _, input := range f.inputs {
		raw, err := cas.ReadLimitContext(ctx, input.path, input.limit)
		if err != nil {
			return err
		}
		if (raw == nil) != (input.raw == nil) || !bytes.Equal(raw, input.raw) {
			slog.Info("asks: messaging facts input changed", "path", input.path, "prepared_bytes", len(input.raw), "current_bytes", len(raw))
			return errOldMessageFacts
		}
	}
	return ctx.Err()
}

// currentMessagingFacts returns the published messaging facts, preparing them
// again when a registration write or a concurrent republication has cleared
// them. Call it outside Book, directory and policy locks. A receiver's
// enrollment is recorded, so neither party needs to be running.
func (d *applicationDirectory) currentMessagingFacts(ctx context.Context) (*messagePartyFacts, error) {
	if roles := d.roles.Load(); roles != nil && roles.messaging != nil {
		return roles.messaging, nil
	}
	facts, err := d.refreshMessagePartyFacts(ctx)
	if err != nil {
		return nil, classedError{"messages: native roles unavailable", err}
	}
	return facts, nil
}

type messagingFactsKey struct{}

// withMessagingFacts carries facts prepared outside locks into the policy
// owner's permit admission, which must not prepare them under its locks.
func withMessagingFacts(ctx context.Context, facts *messagePartyFacts) context.Context {
	return context.WithValue(ctx, messagingFactsKey{}, facts)
}

// messagingFactsFor is the published facts, or those this operation prepared.
// Either must still be current where it is used.
func (d *applicationDirectory) messagingFactsFor(ctx context.Context) *messagePartyFacts {
	if roles := d.roles.Load(); roles != nil && roles.messaging != nil {
		return roles.messaging
	}
	facts, _ := ctx.Value(messagingFactsKey{}).(*messagePartyFacts)
	return facts
}

// refreshMessageParties runs only in outer eligibility preparation, before any
// Book, directory or policy edit lock. Native and person-answer checks stay at
// their existing owner. Publication reuses the exact descriptor CAS fence.
// Published facts whose inputs still read the same are kept, so a decision
// prepares again only after an input changed. A runtime writer that committed
// during the check fails the refresh with changed facts.
func (d *applicationDirectory) refreshMessageParties(ctx context.Context) error {
	if roles := d.roles.Load(); roles != nil && roles.messaging != nil && roles.messaging.owner == d.owner {
		writes := d.agentAdmissionWrites()
		if d.messagePartyFactsStand(ctx, roles.messaging) {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if d.agentAdmissionWrites() != writes {
			return errOldMessageFacts
		}
	}
	_, err := d.refreshMessagePartyFacts(ctx)
	return err
}

// messagePartyFactsStand reports whether published facts still hold: the
// registration inputs read the same, every enrollment reads again as the facts
// recorded it, and no agent admission change landed while they were read. An
// admission change before this check leaves the inputs and enrollments to
// decide.
func (d *applicationDirectory) messagePartyFactsStand(ctx context.Context, facts *messagePartyFacts) bool {
	generation := d.agentAdmissionGeneration()
	if facts.current(ctx) != nil {
		return false
	}
	var agents []messagePartyAgent
	for _, name := range facts.names {
		current := d.currentAgentEnrollment(ctx, name)
		if current.Outcome != applications.OutcomePage || current.Enrollment == nil {
			return false
		}
		if current.Enrollment.State == applications.AgentEnrollmentStateEnrolled {
			agents = append(agents, messagePartyAgent{name, current.Enrollment.Program})
		}
	}
	return slices.Equal(agents, facts.agents) && d.agentAdmissionGeneration() == generation && ctx.Err() == nil
}

// messagePartyRefresh is one preparation of the messaging facts; done closes
// when facts and err are set.
type messagePartyRefresh struct {
	done  chan struct{}
	facts *messagePartyFacts
	err   error
}

// refreshMessagePartyFacts publishes and returns the prepared facts, so a
// caller keeps them even when another writer clears the published roles.
// With a runtime lifetime the preparation runs once for all callers in that
// lifetime and finishes after a caller's context ends, so the next caller
// finds the facts published. A caller waits for it until its own context
// ends.
func (d *applicationDirectory) refreshMessagePartyFacts(ctx context.Context) (*messagePartyFacts, error) {
	life := d.pendingLife
	if life == nil {
		// Without a runtime lifetime the caller reads the facts itself, and
		// a registration written during the read is read again as the
		// shared run reads it.
		var facts *messagePartyFacts
		var err error
		for attempt := 0; attempt < partyRunSettles; attempt++ {
			if facts, err = d.prepareMessagePartyFacts(ctx); err == nil || ctx.Err() != nil {
				break
			}
		}
		return facts, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	for attempt := 0; ; attempt++ {
		run, joined := d.messagePartyRun(ctx, life)
		select {
		case <-run.done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		// A joined run may have started before this caller's registration
		// change; one fresh run reads it while the caller has time left.
		if run.err != nil && joined && attempt == 0 && ctx.Err() == nil {
			continue
		}
		return run.facts, run.err
	}
}

// partyRunBudget is how many times the first caller's remaining time a
// shared preparation may take.
const partyRunBudget = 4

// partyRunSettles bounds how many times one shared run reads the facts.
const partyRunSettles = 3

// messagePartyRun returns the preparation in flight, joined, or starts one
// bounded by life and by partyRunBudget times ctx's remaining time.
func (d *applicationDirectory) messagePartyRun(ctx, life context.Context) (run *messagePartyRefresh, joined bool) {
	d.partyRefreshMu.Lock()
	defer d.partyRefreshMu.Unlock()
	if d.partyRefresh != nil {
		return d.partyRefresh, true
	}
	run = &messagePartyRefresh{done: make(chan struct{})}
	d.partyRefresh = run
	runCtx, stop := life, context.CancelFunc(func() {})
	if deadline, ok := ctx.Deadline(); ok {
		runCtx, stop = context.WithTimeout(life, partyRunBudget*time.Until(deadline))
	}
	go func() {
		defer stop()
		// A registration written during the read fails it as changed facts
		// or as an unavailable enrollment. The run reads again, up to
		// partyRunSettles times, and publishes the settled facts.
		for attempt := 0; attempt < partyRunSettles; attempt++ {
			run.facts, run.err = d.prepareMessagePartyFacts(runCtx)
			if run.err == nil || runCtx.Err() != nil {
				break
			}
		}
		d.partyRefreshMu.Lock()
		if d.partyRefresh == run {
			d.partyRefresh = nil
		}
		d.partyRefreshMu.Unlock()
		close(run.done)
	}()
	return run, false
}

// messagePartyTiming sums, for one facts preparation, the time spent in each
// stage. Its fields are updated through add only.
type messagePartyTiming struct {
	mu                                                 sync.Mutex
	lockWait, registration, enrollment, image, publish time.Duration
}

type messagePartyTimingKey struct{}

// partyTimingFrom is the timing a facts preparation carries in ctx, or nil.
func partyTimingFrom(ctx context.Context) *messagePartyTiming {
	t, _ := ctx.Value(messagePartyTimingKey{}).(*messagePartyTiming)
	return t
}

type partyStage int

const (
	partyStageLockWait partyStage = iota
	partyStageRegistration
	partyStageEnrollment
	partyStageImage
	partyStagePublish
)

// add adds the time since start to stage. A nil timing records nothing.
func (t *messagePartyTiming) add(stage partyStage, start time.Time) {
	if t == nil {
		return
	}
	elapsed := time.Since(start)
	t.mu.Lock()
	defer t.mu.Unlock()
	switch stage {
	case partyStageLockWait:
		t.lockWait += elapsed
	case partyStageRegistration:
		t.registration += elapsed
	case partyStageEnrollment:
		t.enrollment += elapsed
	case partyStageImage:
		t.image += elapsed
	case partyStagePublish:
		t.publish += elapsed
	}
}

func (d *applicationDirectory) prepareMessagePartyFacts(ctx context.Context) (published *messagePartyFacts, err error) {
	d.partyPrepared.Add(1)
	timing := &messagePartyTiming{}
	ctx = context.WithValue(ctx, messagePartyTimingKey{}, timing)
	began := time.Now()
	agentsRead := 0
	defer func() {
		if err != nil {
			d.roles.Store(nil)
		}
		timing.mu.Lock()
		attrs := []any{"total_ms", time.Since(began).Milliseconds(),
			"lock_wait_ms", timing.lockWait.Milliseconds(), "registration_read_ms", timing.registration.Milliseconds(),
			"enrollment_read_ms", timing.enrollment.Milliseconds(), "image_verification_ms", timing.image.Milliseconds(),
			"roles_build_ms", timing.publish.Milliseconds(), "applications", agentsRead, "failed", err != nil}
		timing.mu.Unlock()
		if err != nil {
			attrs = append(attrs, "error", err)
		}
		slog.Info("asks: messaging facts preparation", attrs...)
	}()
	lockStart := time.Now()
	locked := d.lock(ctx)
	timing.add(partyStageLockWait, lockStart)
	if !locked {
		return nil, ctx.Err()
	}
	readStart := time.Now()
	var names []string
	var marks map[string]selfMark
	facts := &messagePartyFacts{owner: d.owner}
	func() {
		defer d.unlock()
		err = d.withRegistrationReadLocked(ctx, func(legacy map[string]wire.ApplicationDescriptor) error {
			if d.v3 == nil {
				return errors.New("asks: messaging registration owner unavailable")
			}
			currentMarks, base, e := d.readSelfMarksAtDescriptorLocked(ctx)
			if e != nil {
				return e
			}
			marks = currentMarks
			for name := range legacy {
				names = append(names, name)
			}
			for name, entry := range d.v3.entries {
				if _, alreadyIncluded := legacy[name]; !alreadyIncluded && entry.servesApplication(name) {
					names = append(names, name)
				}
			}
			sort.Strings(names)
			paths := []messagePartyInput{
				{path: filepath.Join(d.dir, "descriptors.json"), limit: d.store.MaxBytes},
				{path: filepath.Join(d.dir, selfRegisteredFile), limit: d.store.MaxBytes, raw: bytes.Clone(base.Data)},
				{path: filepath.Join(d.v3.dir, "index.json"), limit: applicationV3IndexLimit},
			}
			for _, name := range names {
				if entry, ok := d.v3.entries[name]; ok && entry.servesApplication(name) {
					paths = append(paths, messagePartyInput{path: d.v3.filePath(entry.FileRevision), limit: applicationV3ManifestFileLimit})
				}
			}
			paths = append(paths, messagePartyInput{path: filepath.Join(d.dir, connectionsFile), limit: connectionsLimit})
			for i := range paths {
				if i == 1 {
					continue
				}
				raw, e := cas.ReadLimitContext(ctx, paths[i].path, paths[i].limit)
				if e != nil {
					return e
				}
				paths[i].raw = raw
			}
			facts.inputs = paths
			return nil
		})
	}()
	timing.add(partyStageRegistration, readStart)
	if err != nil {
		return nil, err
	}
	if d.partyFactsRead != nil {
		d.partyFactsRead()
	}
	enrollmentStart := time.Now()
	enrollmentDone := false
	defer func() {
		if !enrollmentDone {
			timing.add(partyStageEnrollment, enrollmentStart)
		}
	}()
	for _, name := range names {
		agentsRead++
		current := d.currentAgentEnrollment(ctx, name)
		if current.Outcome != applications.OutcomePage || current.Enrollment == nil {
			return nil, fmt.Errorf("asks: current messaging enrollment unavailable: %s: %s %s", name, current.Outcome, current.Reason)
		}
		mark := marks[name]
		if mark.Kind == "agent" && mark.Agent != nil && mark.Agent.State == "enrolled" && current.Enrollment.State != applications.AgentEnrollmentStateEnrolled {
			return nil, errors.New("asks: enrolled messaging identity unavailable")
		}
		if current.Enrollment.State == applications.AgentEnrollmentStateEnrolled {
			if current.Enrollment.Program == "" {
				return nil, errors.New("asks: messaging program unavailable")
			}
			facts.agents = append(facts.agents, messagePartyAgent{name, current.Enrollment.Program})
		}
	}
	timing.add(partyStageEnrollment, enrollmentStart)
	enrollmentDone = true
	facts.names = names
	publishLock := time.Now()
	locked = d.lock(ctx)
	timing.add(partyStageLockWait, publishLock)
	if !locked {
		return nil, ctx.Err()
	}
	defer d.unlock()
	publishStart := time.Now()
	defer timing.add(partyStagePublish, publishStart)
	if err := d.withRegistrationMessageFactsLocked(ctx, func(map[string]wire.ApplicationDescriptor) error { return nil }, facts); err != nil {
		return nil, err
	}
	d.agentClass.Store(facts)
	return facts, nil
}

func (a *runtimeAsks) checkAnswerParties(ctx context.Context, who answerer, p asks.Parties) error {
	if err := refuseConnectorAnswerer(who); err != nil {
		return err
	}
	if a.rights == nil || a.rights.applications == nil {
		return errors.New("asks: answerer facts unavailable")
	}
	if err := a.connectorTarget(p); err != nil {
		return err
	}
	d := a.rights.applications
	roles := d.roles.Load()
	check, err := a.rights.answererCheck(who.subject.Account, who.subject.Program, who.publisher)
	if err != nil {
		return err
	}
	if d.roles.Load() != roles {
		return errors.New("asks: answerer roles changed")
	}
	if err := check.Party(p); err != nil {
		return err
	}
	permittedPair, err := a.rights.messagingPairAllowed(ctx)
	if err != nil {
		return err
	}
	if d.roles.Load() != roles {
		return errors.New("asks: answerer roles changed")
	}
	if permittedPair {
		return asks.ErrAnswererForbidden
	}
	return nil
}

// messagingPairAllowed checks for any two enrolled agent programs with a
// current message permit in either direction. A direct answerer is held while
// such a pair exists, irrespective of the question's target (Q32, §12A).
// Locked answer callbacks read immutable facts and bounded CAS inputs only.
// Exact application.message decisions are non-meta reads; they do not refresh,
// acquire a policy edit lock, or enter Book/directory/native inventory owners.
func (r *runtimeRights) messagingPairAllowed(ctx context.Context) (bool, error) {
	if r == nil || r.applications == nil || r.policy == nil {
		return false, errors.New("asks: messaging relationship metadata unavailable")
	}
	d := r.applications
	roles := d.roles.Load()
	if roles == nil || roles.messaging == nil || roles.messaging.owner != r.owner {
		return false, errors.New("asks: messaging eligibility preparation unavailable")
	}
	facts := roles.messaging
	if err := facts.current(ctx); err != nil {
		d.roles.CompareAndSwap(roles, nil)
		return false, err
	}
	permitted := false
	revision := ""
pairs:
	for i, source := range facts.agents {
		for _, other := range facts.agents[i+1:] {
			if err := ctx.Err(); err != nil {
				return false, err
			}
			if identity.SameSubjectProgram(source.program, other.program) {
				continue
			}
			forward := r.decide(ctx, rights.Subject{Account: r.owner, Program: source.program}, ActionApplicationMessage, "app:"+other.name)
			reverse := r.decide(ctx, rights.Subject{Account: r.owner, Program: other.program}, ActionApplicationMessage, "app:"+source.name)
			for _, decision := range []rights.Decision{forward, reverse} {
				if decision.PolicyRevision == "" || revision != "" && revision != decision.PolicyRevision {
					return false, errors.New("asks: messaging policy changed")
				}
				revision = decision.PolicyRevision
			}
			fp, err := messagePartyPermit(forward.Outcome)
			if err != nil {
				return false, err
			}
			rp, err := messagePartyPermit(reverse.Outcome)
			if err != nil {
				return false, err
			}
			if fp || rp {
				permitted = true
				break pairs
			}
		}
	}
	if err := facts.current(ctx); err != nil {
		d.roles.CompareAndSwap(roles, nil)
		return false, err
	}
	if d.roles.Load() != roles {
		return false, errors.New("asks: messaging roles changed")
	}
	return permitted, ctx.Err()
}

func messagePartyPermit(outcome rights.DecisionOutcome) (bool, error) {
	switch {
	case outcome == rights.DecisionOutcomePermitted:
		return true, nil
	case enforce.Evaluated(outcome) && outcome != rights.DecisionOutcomeUnknownAction:
		return false, nil
	default:
		// An evaluated UnknownAction supplies no trusted relationship metadata.
		// ASK-R6 cannot interpret that uncertainty as an absent relationship.
		return false, errors.New("asks: current messaging grant unavailable")
	}
}
