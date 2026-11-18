package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	legacy "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	watch "github.com/openabstractions/abstraction-watch/go"
)

// One service-owned occurrence captures a group of unresolved programs. The
// native person answer acts only on these revisions, Specs and held image hashes.
// RuntimeBound questions lose this in-memory authority when the service exits.
type shippedProgramReview struct {
	effectMu                    sync.Mutex
	mu                          sync.Mutex
	d                           *applicationDirectory
	k                           *selfRegisteredQuestions
	latest                      []shippedImageReviewCandidate
	occurrence, question        string
	members                     []programReviewMember
	ctx                         context.Context
	cancel                      context.CancelFunc
	stopOnce                    sync.Once
	stopErr                     error
	report                      func(error)
	failedKey, failedRevision   string
	admit                       func(string, string, map[string]string) (asks.Record, string, error)
	observe                     func(string, string) (asks.Record, string, error)
	withdraw                    func(string) (bool, error)
	requestScope, requestKey    string
	requestSlots                map[string]string
	uncertain, stale, following bool
	dismissed                   map[string]programReviewMember
	expired                     map[string]string
	recheck                     atomic.Pointer[watch.Recheck]
	queued                      atomic.Uint64
	validated                   uint64
	retry                       bool
	lockProviderMask            func(context.Context, []string) (func(), bool)
	lockProviderIntent          func(context.Context) (programReviewIntent, func(), error)
	// The answered runner survives releasing effectMu for provider publication.
	// Other question work waits or requests a check when the runner ends.
	keeping        chan struct{}
	checkAfterKeep bool
	// effectMu protects the exact receipts and retry timer. The wake worker
	// reads and notifies independently of the worker that owns questions.
	keepWakes       map[ownRegistrationKeep]groupedKeepWake
	keepWakeRecheck *watch.Recheck
	keepWakeRetry   *time.Timer
}

type programReviewMember struct {
	record     registration.Registration
	fact       asks.ProgramReviewTarget
	declaredBy string
	reading    programReviewReading
	digest     string
}

func programReviewSpecDigest(spec registration.RegistrationSpec) string {
	raw, err := json.Marshal(spec)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func (d *applicationDirectory) programReviewRecord(ctx context.Context, key string) (record registration.Registration, removing bool, declaredBy string, ok bool) {
	if d == nil || !d.lock(ctx) {
		return
	}
	defer d.unlock()
	if d.v3 == nil {
		return
	}
	err := d.withRegistrationReadLocked(ctx, func(map[string]legacy.ApplicationDescriptor) error {
		record, ok = d.v3.programRecord(key)
		removing = d.v3.programApprovals[key].Removing
		declaredBy = d.v3.programDeclarers[key]
		if !ok {
			return nil
		}
		raw, err := registrationEncoded(registration.EncodeRegistration, &record)
		if err != nil {
			return err
		}
		copy, err := registration.DecodeRegistration(raw)
		if err == nil {
			record = *copy
		}
		return err
	})
	ok = ok && err == nil
	return
}

func (g *shippedProgramReview) snapshot(ctx context.Context, candidates []shippedImageReviewCandidate) {
	g.effectMu.Lock()
	defer g.effectMu.Unlock()
	g.mu.Lock()
	defer g.mu.Unlock()
	g.latest = append([]shippedImageReviewCandidate{}, candidates...)
	if g.k != nil {
		if err := g.askLocked(ctx, "", false); err != nil {
			g.report(err)
		}
	}
}

func (g *shippedProgramReview) attach(k *selfRegisteredQuestions) {
	if g == nil || k == nil {
		return
	}
	g.effectMu.Lock()
	defer g.effectMu.Unlock()
	g.mu.Lock()
	defer g.mu.Unlock()
	g.k = k
	if k.programReview != g {
		k.programReview = g
	}
	g.d = k.d
	g.ctx, g.cancel = context.WithCancel(k.ctx)
	reviewCtx := g.ctx
	g.d.reviewProgramReplacement = func(key, previous, revision string, grouped bool) (bool, error) {
		return g.reviewProgramReplacement(reviewCtx, key, previous, revision, grouped)
	}
	g.recheck.Store(watch.NewRecheck(g.ctx, 0, g.recheckQuestion))
	g.d.requestGroupedProgramReview = g.requestRecheck
	g.keepWakeRecheck = watch.NewRecheck(g.ctx, 0, g.retryGroupedKeepWakes)
	if err := g.askLocked(g.ctx, "", false); err != nil {
		g.report(err)
	}
}

// need raises the program review of registration key at a need for one of
// its models: a program whose image changed always has a live question the
// person can answer. The review asked is followed while pending; one that
// expired is asked anew, and a key the start did not review joins it.
func (g *shippedProgramReview) need(key string) {
	if g == nil || key == "" {
		return
	}
	g.effectMu.Lock()
	defer g.effectMu.Unlock()
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.k == nil || g.d == nil {
		return
	}
	record, removing, _, ok := g.d.programReviewRecord(g.ctx, key)
	if !ok || removing || !programNeedsGroupReview(record, "") {
		return
	}
	known := false
	for i, candidate := range g.latest {
		if candidate.Key == key {
			g.latest[i].Revision = record.Revision
			known = true
		}
	}
	if !known {
		g.latest = append(g.latest, shippedImageReviewCandidate{key, record.Revision, "identity:unavailable"})
	}
	if err := g.askLocked(g.ctx, key, false); err != nil {
		g.report(err)
	}
}

func (g *shippedProgramReview) followReviewRecord(record asks.Record) {
	if !g.following {
		g.following = true
		go g.follow(record, g.occurrence)
	}
}

func (g *shippedProgramReview) follow(watched asks.Record, occurrence string) {
	id := watched.ID
	var expiry <-chan time.Time
	if watched.Pending() {
		timer := time.NewTimer(time.Until(g.k.a.book.PendingUntil(watched)))
		defer timer.Stop()
		expiry = timer.C
	}
	select {
	case <-g.ctx.Done():
		return
	case <-g.k.a.book.Decided(id):
	case <-expiry:
	}
	g.effectMu.Lock()
	defer g.effectMu.Unlock()
	g.mu.Lock()
	if g.ctx.Err() != nil || g.keeping != nil || g.stale || g.question != id || g.occurrence != occurrence {
		g.mu.Unlock()
		return
	}
	g.following = false
	record, found, err := g.k.a.book.ApplicationRecord(id)
	if err != nil {
		g.retryLocked()
		g.mu.Unlock()
		g.report(err)
		return
	}
	if !found || record.Pending() || record.AnsweredBy != asks.AnsweredByOperator || !g.reviewRecordMatches(record) {
		g.mu.Unlock()
		if !found {
			g.requestRecheck()
		}
		return
	}
	g.rememberDisposition(record)
	if record.Option != "keep" {
		g.mu.Unlock()
		g.requestRecheck()
		return
	}
	members := append([]programReviewMember{}, g.members...)
	if !g.reviewMembersCurrent(g.ctx, members) {
		err = errors.Join(errors.New("program review: answered facts changed"), g.retireLocked())
		g.retryLocked()
		g.mu.Unlock()
		g.report(err)
		return
	}
	done := make(chan struct{})
	g.keeping = done
	g.mu.Unlock()
	keepErr := g.keepCaptured(g.ctx, id, members)
	g.mu.Lock()
	err = errors.Join(keepErr, g.retireLocked())
	g.keeping = nil
	check := g.checkAfterKeep
	g.checkAfterKeep = false
	close(done)
	g.mu.Unlock()
	if keepErr == nil || check {
		g.requestRecheck()
	}
	if err != nil && g.ctx.Err() == nil {
		g.report(err)
	}
}

func (g *shippedProgramReview) openQuestion(key, revision string) string {
	if g == nil {
		return ""
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.k == nil || g.stale || g.validated != g.queued.Load() || g.question == "" {
		return ""
	}
	for _, member := range g.members {
		if member.record.Key == key && member.record.Revision == revision {
			record, found, err := g.k.a.book.ApplicationRecord(g.question)
			if err == nil && found && record.Pending() && g.reviewRecordMatches(record) {
				return g.question
			}
		}
	}
	return ""
}

func (g *shippedProgramReview) providerQuestion(name string) string {
	if g == nil {
		return ""
	}
	g.mu.Lock()
	key, revision := "", ""
	for _, member := range g.members {
		for _, facet := range member.record.Spec.Providers {
			if facet.Name == name {
				key, revision = member.record.Key, member.record.Revision
			}
		}
	}
	g.mu.Unlock()
	if key == "" {
		return ""
	}
	return g.openQuestion(key, revision)
}

func (g *shippedProgramReview) captures(key, revision string) bool {
	if g == nil {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, member := range g.members {
		if member.record.Key == key && member.record.Revision == revision {
			return true
		}
	}
	return false
}

func programNeedsGroupReview(record registration.Registration, _ string) bool {
	return record.Verification == registration.VerificationChanged || record.State == registration.StatePendingApproval && (record.Verification == registration.VerificationVerified || record.Verification == registration.VerificationUnverified)
}

// A Panel's normal conditional Replace has already captured a fresh image.
// For a program in this service-owned snapshot, update the existing group
// rather than issuing a parallel one-program prompt. The Replace supplies no
// Keep: the new group still requires its own actual native person answer.
func (g *shippedProgramReview) reviewRegistered(ctx context.Context, key, revision string) (bool, error) {
	return g.reviewProgramReplacement(ctx, key, "", revision, false)
}

func (g *shippedProgramReview) reviewProgramReplacement(ctx context.Context, key, previous, revision string, grouped bool) (bool, error) {
	if g == nil {
		return false, nil
	}
	g.effectMu.Lock()
	defer g.effectMu.Unlock()
	if previous == "" && revision != "" && g.d.lockRead(ctx) {
		grouped = g.d.groupedReplaceRevisions[key] == revision
		g.d.mu.RUnlock()
	}
	g.mu.Lock()
	known := grouped
	for _, member := range g.members {
		if member.record.Key == key && (member.record.Revision == revision || member.record.Revision == previous) {
			known = true
		}
	}
	g.mu.Unlock()
	if !known {
		return false, nil
	}
	for g.keeping != nil {
		done := g.keeping
		g.effectMu.Unlock()
		select {
		case <-done:
		case <-ctx.Done():
		}
		g.effectMu.Lock()
		if err := ctx.Err(); err != nil {
			return true, err
		}
	}
	record, removing, _, ok := g.d.programReviewRecord(ctx, key)
	if !ok || removing || record.Revision != revision || record.State != registration.StatePendingApproval {
		return true, errors.New("program review: replacement is no longer current")
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	finish := func() (bool, error) {
		matchesReplacement := func(member programReviewMember) bool {
			return member.record.Key == key && member.record.Revision == revision
		}
		// A person completed a Replace for a member of this review. A
		// concurrent pass may already have published its surviving siblings.
		if g.requestKey != "" && !slices.ContainsFunc(g.members, matchesReplacement) {
			g.stale = true
		}
		err := g.askLocked(ctx, key, true)
		current := slices.ContainsFunc(g.members, matchesReplacement)
		if err == nil && (!current || g.question == "") {
			err = errors.New("program review: native question unavailable")
		}
		if err == nil {
			question, found, readErr := g.k.a.book.ApplicationRecord(g.question)
			if readErr != nil {
				err = readErr
			} else if !found || !question.Pending() {
				err = errors.New("program review: no live native question")
			}
		}
		if err != nil {
			g.failedKey, g.failedRevision = key, revision
		}
		return true, err
	}
	for i, candidate := range g.latest {
		if candidate.Key == key {
			g.latest[i].Revision = revision
			return finish()
		}
	}
	g.latest = append(g.latest, shippedImageReviewCandidate{key, revision, "approval:pending"})
	return finish()
}

func (g *shippedProgramReview) unavailable(key, revision string) bool {
	if g == nil {
		return false
	}
	g.mu.Lock()
	failed := g.failedKey == key && g.failedRevision == revision
	g.mu.Unlock()
	if failed {
		return true
	}
	return g.captures(key, revision) && g.openQuestion(key, revision) == ""
}

func (d *applicationDirectory) programReviewPredecessorCurrent(ctx context.Context, key, revision, program, question string) bool {
	if d == nil || !d.lock(ctx) {
		return false
	}
	// Book owns the enclosing callback. Its caller drains retirements after it returns.
	defer d.releaseDirectoryLock()
	if d.v3 == nil {
		return false
	}
	current := false
	err := d.withRegistrationReadLocked(ctx, func(map[string]legacy.ApplicationDescriptor) error {
		record, ok := d.v3.programRecord(key)
		approval := d.v3.programApprovals[key]
		current = ok && record.Revision == revision && record.Spec.Program == program && !approval.Removing && approval.Question == question && approval.Revision == revision && d.v3.programPending(key, record)
		return nil
	})
	return err == nil && current
}

func (d *applicationDirectory) pendingProgramReviewCandidates(ctx context.Context) ([]shippedImageReviewCandidate, error) {
	if d == nil || !d.lock(ctx) {
		return nil, errors.New("program review: registration owner unavailable")
	}
	defer d.unlock()
	if d.v3 == nil {
		return nil, errors.New("program review: registration owner unavailable")
	}
	rows := []shippedImageReviewCandidate{}
	err := d.withRegistrationReadLocked(ctx, func(map[string]legacy.ApplicationDescriptor) error {
		for key, record := range d.v3.programs {
			approval := d.v3.programApprovals[key]
			if record.State == registration.StateDisabled || record.IdentityEvidence != registration.IdentityEvidenceProgram ||
				len(record.Spec.Providers) == 0 || approval.Removing {
				continue
			}
			if record.Verification == registration.VerificationChanged {
				// The Registry recovers the review from its committed reading.
				// Capture admits only the same held image within the tools tree.
				rows = append(rows, shippedImageReviewCandidate{key, record.Revision, "identity:unavailable"})
				continue
			}
			// A first Keep is still owned by self-registration unless a
			// grouped review for this revision has already been issued.
			asked := approval.Review != "" && (approval.Review == record.Revision || strings.HasPrefix(approval.Review, record.Revision+":"))
			if record.State == registration.StatePendingApproval && asked {
				rows = append(rows, shippedImageReviewCandidate{key, record.Revision, "approval:pending"})
			}
		}
		return nil
	})
	return rows, err
}

// markProgramReview records, with each member's registration, the revision a
// grouped review asked the person about, so pendingProgramReviewCandidates
// raises that review again after a restart. Persist the mark without the
// programs-changed callback because it leaves the projection unchanged.
func (d *applicationDirectory) markProgramReview(ctx context.Context, members []programReviewMember, question string, releaseProvider func()) error {
	// This transaction can also repair the Registry. Settle its checked host
	// view after releasing the Registry and provider fences, so the review
	// mark does not leave the same serving binding unpublished.
	ctx, finish := d.hostBindingOwner.Load().beginHostAuthorityEdit(ctx, "")
	if finish == nil {
		releaseProvider()
		return errHostAdoptionActive
	}
	defer finish()
	// Settle only after the directory and the older off-list fence release.
	defer d.settleAgentAdmissionChange(ctx)()
	if !d.lock(ctx) {
		releaseProvider()
		return ctx.Err()
	}
	defer d.unlockWithProviderFence(releaseProvider)
	if d.v3 == nil {
		return errors.New("program review: registration owner unavailable")
	}
	err := d.withRegistrationStorageLocked(ctx, func(map[string]legacy.ApplicationDescriptor) error {
		for _, member := range members {
			if !member.reading.matches(d.v3, member.record.Key) {
				return errors.New("program review: registration changed before recording the question")
			}
		}
		changed := false
		for _, member := range members {
			key := member.record.Key
			approval := d.v3.programApprovals[key]
			mark := member.reviewMark(question)
			if approval.Review != mark {
				approval.Review = mark
				d.v3.programApprovals[key] = approval
				changed = true
			}
		}
		if !changed {
			return nil
		}
		if err := d.v3.persistLocked(ctx, maps.Clone(d.v3.entries)); err != nil {
			return fmt.Errorf("program review: recording the asked review: %w", err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, member := range members {
		if member.fact.Supported {
			if d.groupedReplaceRevisions == nil {
				d.groupedReplaceRevisions = make(map[string]string)
			}
			d.groupedReplaceRevisions[member.record.Key] = member.record.Revision
		}
	}
	return nil
}
