package main

import (
	"context"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"maps"
	"reflect"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	legacy "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
)

type groupedProgramKeep struct {
	reading  programReviewReading
	image    *oasetup.HeldApplicationManifest
	source   applicationV3Source
	config   []string
	verified string
}

type groupedKeepReceipt struct {
	key, epoch, spec, verificationReason string
	verification                         registration.Verification
	source                               applicationV3Source
	keep                                 ownRegistrationKeep
}

type groupedKeepWake struct {
	receipt        groupedKeepReceipt
	directoryWoken bool
	providerWoken  bool
	settleHolds    bool
}

func (d *applicationDirectory) prepareGroupedProgramKeep(ctx context.Context, reading programReviewReading, image *oasetup.HeldApplicationManifest, digest string) (groupedProgramKeep, error) {
	proof := groupedProgramKeep{reading: reading, image: image, verified: registrationTime(d.now())}
	key := applicationV3HeldKey(image)
	if reading.record.IdentityEvidence != registration.IdentityEvidenceProgram || key == "" || digest == "" ||
		!registrationProgramCodeAccepted(image.Code, image.Proof) || image.Recheck(ctx) != nil {
		return proof, errors.New("program review: current image unavailable")
	}
	proof.source = applicationV3Source{
		Program: reading.record.Spec.Program, FileKey: key, Code: image.Code, Proof: image.Proof, ImageSHA256: digest,
	}
	prior := reading.source
	if prior.MachineCore && prior.FileKey == key && prior.Code == image.Code && prior.Proof == image.Proof && prior.ImageSHA256 == digest {
		if err := validateRetainedMachineCoreImage(ctx, image, digest); err != nil {
			return proof, err
		}
		proof.source = prior
	}
	var err error
	proof.config, err = providerConfigKeys(reading.record.Spec, d.programConfigKeyKnown)
	if err != nil {
		return proof, err
	}
	return proof, nil
}

// keepCaptured runs while follow owns the exact answered occurrence. It
// preflights the complete snapshot before committing any supported member.
func (g *shippedProgramReview) keepCaptured(ctx context.Context, question string, members []programReviewMember) error {
	holds := make([]*oasetup.HeldApplicationManifest, 0, len(members))
	defer func() {
		for _, held := range holds {
			held.Close()
		}
	}()
	intents := g.lockProviderIntent
	if intents == nil {
		intents = func(context.Context) (programReviewIntent, func(), error) {
			return programReviewIntent{}, func() {}, nil
		}
	}
	intent, release, err := intents(ctx)
	if err != nil {
		return err
	}
	release()
	prepared := make([]groupedProgramKeep, 0, len(members))
	for _, member := range members {
		current, ok := g.d.programReviewReading(ctx, member.record.Key)
		if !ok || !reflect.DeepEqual(current, member.reading) || !intent.permits(current) ||
			!programNeedsGroupReview(current.record, member.fact.Cause) {
			return errors.New("program review: revision or intent changed")
		}
		held, digest, err := captureProgramReviewImage(ctx, member.fact.Program)
		if err != nil {
			return err
		}
		holds = append(holds, held)
		if digest != member.fact.Image || applicationV3HeldKey(held) != member.fact.FileKey ||
			programReviewMemberDigest(member, held.Code, held.Proof) != member.digest {
			return errors.New("program review: current image changed")
		}
		if member.fact.Supported {
			proof, err := g.d.prepareGroupedProgramKeep(ctx, current, held, digest)
			if err != nil {
				return err
			}
			prepared = append(prepared, proof)
		}
	}

	configAttempt := false
	defer func() {
		if configAttempt {
			g.d.reconcileProviderConfigAttempt(ctx)
		}
	}()
	for _, proof := range prepared {
		if len(proof.config) != 0 {
			configAttempt = true
			if err := ctx.Err(); err != nil {
				return err
			}
			if g.d.programConfigKeep == nil || g.d.programConfigKeep(ctx, proof.source.Program, proof.config) != nil {
				return errors.New("program review: could not prepare the held program's configuration")
			}
			if err := proof.image.Recheck(ctx); err != nil {
				return err
			}
		}
	}
	for _, proof := range prepared {
		if err := g.checkGroupedKeepAnswer(ctx, question); err != nil {
			return err
		}
		intent, release, err := intents(ctx)
		if err != nil {
			return err
		}
		if err := g.keepGroupedProgram(ctx, question, proof, intent, release); err != nil {
			return err
		}
	}
	return nil
}

func (g *shippedProgramReview) checkGroupedKeepAnswer(ctx context.Context, question string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.keeping == nil || g.stale || g.question != question {
		return errors.New("program review: answered occurrence is no longer current")
	}
	record, found, err := g.k.a.book.ApplicationRecord(question)
	if err != nil {
		return err
	}
	if !found || record.Pending() || record.Option != "keep" || record.AnsweredBy != asks.AnsweredByOperator || !g.reviewRecordMatches(record) {
		return errors.New("program review: answered occurrence is no longer current")
	}
	return nil
}

func (g *shippedProgramReview) keepGroupedProgram(ctx context.Context, question string, proof groupedProgramKeep, intent programReviewIntent, release func()) error {
	d := g.d
	expected := proof.reading
	key := expected.record.Key
	candidate := expected.record
	candidate.State = registration.StatePendingApproval
	candidate.Verification, candidate.VerificationReason = registration.VerificationVerified, ""
	if proof.source.Proof == identity.ProofUnsigned {
		candidate.Verification, candidate.VerificationReason = registration.VerificationUnverified, "identity:unsigned"
	}
	candidate.Verified = proof.verified
	capture := programRegistrationEdit(expected.record.Revision, false, candidate, &proof.source, expected.declaredBy, false, true, nil)
	var receipt groupedKeepReceipt
	// This path wakes from the exact receipt after both mutation locks release.
	out := d.editProgramRegistrationWithEffects(ctx, release, programRegistrationEffects{deferWake: true, hostCarryKey: key}, func(s *applicationV3Registrations, next map[string]applicationV3Registration) (registration.Change, error) {
		if ctx.Err() != nil || !validProgramQuestionID(question) || !intent.permits(expected) || !expected.matches(s, key) ||
			proof.image == nil || proof.image.Recheck(ctx) != nil {
			return registration.Change{Outcome: registration.OutcomeConflict}, nil
		}

		// Grouped approval changes the whole admitted Program's image, while
		// preserving its exact compatibility facets and their source details.
		compatibility, inputs := s.programCompatibility[key], s.programInputDigests[key]
		stage, err := capture(s, next)
		if err != nil || stage.Outcome != registration.OutcomeApplied {
			return stage, err
		}
		s.programCompatibility[key], s.programInputDigests[key] = compatibility, inputs
		s.programFacetSources[key], s.programFacetDigests[key] = maps.Clone(expected.sources), maps.Clone(expected.digests)
		prepared, exists := s.programRecord(key)
		approval := s.programApprovals[key]
		approval.Question, approval.Revision = question, prepared.Revision
		if !exists || !programKeepCurrent(prepared, proof.source, approval, proof.source.Program, proof.source.FileKey, question) {
			return registration.Change{}, errors.New("program review: prepared image does not match the answer")
		}
		s.programApprovals[key] = approval
		s.applyProgramKeepLocked(next, prepared, prepared.Spec, expected.record.Revision, stage.Revision)
		committed, _ := s.programRecord(key)
		receipt = groupedKeepReceipt{
			key: committed.Key, epoch: committed.Epoch, spec: programReviewSpecDigest(committed.Spec),
			verification: committed.Verification, verificationReason: committed.VerificationReason, source: proof.source,
			keep: ownRegistrationKeep{Question: question, RequestedRevision: expected.record.Revision, CommittedRevision: committed.Revision},
		}
		return stage, nil
	})
	if receipt.keep.CommittedRevision == "" || (out.Outcome != registration.OutcomeApplied && out.Outcome != registration.OutcomeUnavailable) {
		return errors.New("program review: current-image Keep refused")
	}
	// The native CAS can finish before an error is observed by its caller.
	// Verify the exact receipt and wake after releasing the mutation locks.
	wake := groupedKeepWake{receipt: receipt}
	g.effectMu.Unlock()
	exact, err := d.wakeGroupedKeep(g.ctx, &wake)
	if out.Outcome == registration.OutcomeApplied || exact {
		d.writeGroupedKeepHolds(g.ctx, receipt)
	}
	g.effectMu.Lock()
	if err != nil && g.ctx.Err() == nil {
		g.report(err)
		wake.settleHolds = out.Outcome == registration.OutcomeUnavailable && !exact
		if g.keepWakes == nil {
			g.keepWakes = make(map[ownRegistrationKeep]groupedKeepWake)
		}
		g.keepWakes[receipt.keep] = wake
		g.scheduleGroupedKeepWake()
	}
	if out.Outcome == registration.OutcomeApplied || exact {
		return nil
	}
	if err := g.ctx.Err(); err != nil {
		return err
	}
	if err != nil {
		return errors.New("program review: could not confirm the grouped Keep")
	}
	return errors.New("program review: current-image Keep refused")
}

func (g *shippedProgramReview) retryGroupedKeepWakes(ctx context.Context) {
	if err := g.settleGroupedKeepWakes(ctx); err != nil && ctx.Err() == nil {
		g.report(err)
	}
}

func (g *shippedProgramReview) settleGroupedKeepWakes(ctx context.Context) error {
	g.effectMu.Lock()
	g.keepWakeRetry = nil
	pending := g.keepWakes
	g.keepWakes = nil
	g.effectMu.Unlock()
	var failures []error
	for keep, wake := range pending {
		if ctx.Err() != nil {
			break
		}
		exact, err := g.d.wakeGroupedKeep(ctx, &wake)
		if exact && wake.settleHolds && ctx.Err() == nil {
			g.d.writeGroupedKeepHolds(ctx, wake.receipt)
			wake.settleHolds = false
		}
		if err != nil {
			failures = append(failures, err)
		}
		if err != nil || exact && wake.settleHolds {
			pending[keep] = wake
			continue
		}
		delete(pending, keep)
	}
	g.effectMu.Lock()
	defer g.effectMu.Unlock()
	if g.keepWakes == nil {
		g.keepWakes = pending
	} else {
		maps.Copy(g.keepWakes, pending)
	}
	g.scheduleGroupedKeepWake()
	return errors.Join(failures...)
}

func (d *applicationDirectory) writeGroupedKeepHolds(ctx context.Context, receipt groupedKeepReceipt) {
	d.writeKeptHoldsAfterKeep(ctx, func(current keptIntegration) bool {
		return current.Key == receipt.key && current.Revision == receipt.keep.CommittedRevision &&
			current.Question == receipt.keep.Question && current.Question != ""
	})
}

func (g *shippedProgramReview) scheduleGroupedKeepWake() {
	if len(g.keepWakes) != 0 && g.keepWakeRetry == nil && g.ctx.Err() == nil {
		g.keepWakeRetry = time.AfterFunc(programReviewRetryDelay, g.keepWakeRecheck.Request)
	}
}

func (d *applicationDirectory) wakeGroupedKeep(ctx context.Context, wake *groupedKeepWake) (bool, error) {
	callback, exact, err := d.readGroupedKeepWake(ctx, wake)
	if err != nil {
		return false, errors.Join(errors.New("program review: could not read grouped Keep for observer wake"), err)
	}
	if callback != nil {
		if err := ctx.Err(); err != nil {
			return exact, err
		}
		if err := callback(); err != nil {
			return exact, errors.Join(errors.New("program review: could not wake provider observers"), err)
		}
	}
	wake.providerWoken = exact
	return exact, nil
}

func (d *applicationDirectory) readGroupedKeepWake(ctx context.Context, wake *groupedKeepWake) (func() error, bool, error) {
	if !d.lock(ctx) {
		return nil, false, ctx.Err()
	}
	defer d.unlock()
	if d.v3 == nil {
		return nil, false, errors.New("program review: registry owner unavailable")
	}
	exact := false
	err := d.withRegistrationReadLocked(ctx, func(map[string]legacy.ApplicationDescriptor) error {
		reading, found := programReviewReadingLocked(d.v3, wake.receipt.key)
		exact = found && wake.receipt.matches(reading)
		return nil
	})
	if err != nil || !exact {
		return nil, false, err
	}
	if d.groupedReplaceRevisions[wake.receipt.key] == wake.receipt.keep.RequestedRevision {
		delete(d.groupedReplaceRevisions, wake.receipt.key)
	}
	if !wake.directoryWoken {
		d.notifyLocked()
		wake.directoryWoken = true
	}
	if wake.providerWoken {
		return nil, true, nil
	}
	if d.wakeProgramObservers != nil {
		return d.wakeProgramObservers, true, nil
	}
	callback := d.programsChanged
	if callback == nil {
		return nil, true, nil
	}
	return func() error { callback(); return nil }, true, nil
}

func (receipt groupedKeepReceipt) matches(reading programReviewReading) bool {
	return reading.record.Key == receipt.key && reading.record.Epoch == receipt.epoch &&
		reading.record.Revision == receipt.keep.CommittedRevision && reading.record.State == registration.StateEnabled &&
		reading.record.Verification == receipt.verification && reading.record.VerificationReason == receipt.verificationReason &&
		receipt.spec != "" && programReviewSpecDigest(reading.record.Spec) == receipt.spec &&
		reading.source == receipt.source && reading.approval.Question == receipt.keep.Question && reading.approval.Revision == receipt.keep.CommittedRevision &&
		reading.approval.KeptGeneration == receipt.epoch && !reading.approval.Pending && !reading.approval.Removing &&
		reading.approval.OwnKeep == receipt.keep
}
