package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"sort"

	legacy "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

func registrationHasFacet(s registration.RegistrationSpec, f registration.FacetReference) bool {
	switch f.Kind {
	case registration.FacetKindProvider:
		return slices.ContainsFunc(s.Providers, func(v registration.ProviderFacet) bool { return v.Name == f.Name })
	case registration.FacetKindHost:
		return slices.ContainsFunc(s.Servers, func(v registration.ServerFacet) bool { return v.Name == f.Name })
	case registration.FacetKindRemote:
		return slices.ContainsFunc(s.Remotes, func(v registration.RemoteFacet) bool { return v.Name == f.Name })
	case registration.FacetKindApplication:
		return slices.ContainsFunc(s.Applications, func(v registration.ApplicationFacet) bool { return v.Name == f.Name })
	}
	return false
}

func registrationReferences(s registration.RegistrationSpec) []registration.FacetReference {
	out := []registration.FacetReference{}
	for _, f := range s.Providers {
		out = append(out, registration.FacetReference{Kind: registration.FacetKindProvider, Name: f.Name})
	}
	for _, f := range s.Servers {
		out = append(out, registration.FacetReference{Kind: registration.FacetKindHost, Name: f.Name})
	}
	for _, f := range s.Remotes {
		out = append(out, registration.FacetReference{Kind: registration.FacetKindRemote, Name: f.Name})
	}
	for _, f := range s.Applications {
		out = append(out, registration.FacetReference{Kind: registration.FacetKindApplication, Name: f.Name})
	}
	return out
}

func registrationFacetValue(spec registration.RegistrationSpec, ref registration.FacetReference) any {
	switch ref.Kind {
	case registration.FacetKindProvider:
		for _, f := range spec.Providers {
			if f.Name == ref.Name {
				return f
			}
		}
	case registration.FacetKindHost:
		for _, f := range spec.Servers {
			if f.Name == ref.Name {
				return f
			}
		}
	case registration.FacetKindRemote:
		for _, f := range spec.Remotes {
			if f.Name == ref.Name {
				return f
			}
		}
	case registration.FacetKindApplication:
		for _, f := range spec.Applications {
			if f.Name == ref.Name {
				return f
			}
		}
	}
	return nil
}

func registrationWithoutFacet(spec registration.RegistrationSpec, ref registration.FacetReference) registration.RegistrationSpec {
	switch ref.Kind {
	case registration.FacetKindProvider:
		spec.Providers = slices.DeleteFunc(slices.Clone(spec.Providers), func(f registration.ProviderFacet) bool { return f.Name == ref.Name })
	case registration.FacetKindHost:
		spec.Servers = slices.DeleteFunc(slices.Clone(spec.Servers), func(f registration.ServerFacet) bool { return f.Name == ref.Name })
	case registration.FacetKindRemote:
		spec.Remotes = slices.DeleteFunc(slices.Clone(spec.Remotes), func(f registration.RemoteFacet) bool { return f.Name == ref.Name })
	case registration.FacetKindApplication:
		spec.Applications = slices.DeleteFunc(slices.Clone(spec.Applications), func(f registration.ApplicationFacet) bool { return f.Name == ref.Name })
	}
	return spec
}

func registrationReplaceFacet(spec, incoming registration.RegistrationSpec, ref registration.FacetReference) registration.RegistrationSpec {
	spec = registrationWithoutFacet(spec, ref)
	switch value := registrationFacetValue(incoming, ref).(type) {
	case registration.ProviderFacet:
		spec.Providers = append(spec.Providers, value)
	case registration.ServerFacet:
		spec.Servers = append(spec.Servers, value)
	case registration.RemoteFacet:
		spec.Remotes = append(spec.Remotes, value)
	case registration.ApplicationFacet:
		spec.Applications = append(spec.Applications, value)
	}
	return spec
}

func registrationFacetSourceOf(s *applicationV3Registrations, key string, facet registration.FacetReference) registration.Source {
	if source, ok := s.programFacetSources[key][facet]; ok {
		return source
	}
	v, _ := s.programRecord(key)
	return v.Source
}
func registrationProtectedSource(source registration.Source) bool {
	return source == registration.SourceInstallation || source == registration.SourceProductRecord || source == registration.SourceBuiltIn
}

// Every registry edit enters the existing descriptors CAS. Callers have already
// captured native evidence and authorization; no external owner runs under CAS.
func (d *applicationDirectory) editProgramRegistration(ctx context.Context, edit func(*applicationV3Registrations, map[string]applicationV3Registration) (registration.Change, error)) registration.Change {
	return d.editProgramRegistrationWithFence(ctx, nil, edit)
}

// releaseFence releases the provider view once the registry transaction can no
// longer write. Callbacks run after both locks have been released.
func (d *applicationDirectory) editProgramRegistrationWithFence(ctx context.Context, releaseFence func(), edit func(*applicationV3Registrations, map[string]applicationV3Registration) (registration.Change, error)) registration.Change {
	return d.editProgramRegistrationWithEffects(ctx, releaseFence, programRegistrationEffects{}, edit)
}

type programRegistrationEffects struct {
	deferWake     bool
	replacement   *groupedProgramReplacement
	hostRemovals  []*hostRemoval
	hostCarryKey  string
	hostCarryFrom map[string]string
	turnOn        *programRegistrationTurnOn
}

type programRegistrationTurnOn struct {
	masked    []registration.FacetReference
	clearMask func() error
	maskOnly  bool
	staged    bool
}

type groupedProgramReplacement struct {
	key, previous string
	grouped       bool
}

func (d *applicationDirectory) editProgramRegistrationWithEffects(ctx context.Context, releaseFence func(), effects programRegistrationEffects, edit func(*applicationV3Registrations, map[string]applicationV3Registration) (registration.Change, error)) registration.Change {
	out := registration.Change{Outcome: registration.OutcomeUnavailable, Reason: "registration_owner"}
	if d == nil {
		if releaseFence != nil {
			releaseFence()
		}
		return out
	}
	provider := d.hostBindingOwner.Load()
	ctx, finish := provider.beginHostAuthorityEdit(ctx, "")
	if finish == nil {
		if releaseFence != nil {
			releaseFence()
		}
		return out
	}
	defer finish()
	// A registration write can refuse an enrolled agent: the call returns
	// once the inbox recheck retired what it refuses (ruling 2026-11-28,
	// agent-admission-reuse, 4). Deferred first, it runs after the unlock.
	defer d.settleAgentAdmissionChange(ctx)()
	release := func() {
		if releaseFence != nil {
			unlock := releaseFence
			releaseFence = nil
			unlock()
		}
	}
	defer release()
	if !d.lock(ctx) {
		return out
	}
	changed, recheckGrouped := false, false
	defer func() {
		callback := d.programsChanged
		requestGroupedReview := d.requestGroupedProgramReview
		if changed && !effects.deferWake {
			d.notifyLocked()
		}
		d.unlockWithProviderFence(release)
		if recheckGrouped && requestGroupedReview != nil {
			requestGroupedReview()
		}
		if changed {
			if err := d.reconcileProviderConfigGrants(ctx); err != nil && d.programConfigReport != nil {
				d.programConfigReport(err)
			}
		}
		if changed && !effects.deferWake && callback != nil {
			callback()
		}
	}()
	if d.v3 == nil {
		return out
	}
	err := d.withRegistrationStorageLocked(ctx, func(legacyRows map[string]legacy.ApplicationDescriptor) error {
		next := maps.Clone(d.v3.entries)
		before := d.v3.programKeys()
		var previousHosts map[string]string
		if effects.hostCarryKey != "" && provider != nil && provider.hostAuthorityEdit(ctx) != nil {
			if projected, readErr := d.v3.projectProgramProviders(ctx, effects.hostCarryKey); readErr == nil {
				previousHosts = hostBindingIDs(projected)
				if effects.hostCarryFrom != nil {
					maps.DeleteFunc(previousHosts, func(name, binding string) bool { return effects.hostCarryFrom[name] != binding })
				}
			}
		}
		var err error
		out, err = edit(d.v3, next)
		if effects.turnOn != nil && effects.turnOn.staged {
			changed = true
		}
		if err != nil || out.Outcome != registration.OutcomeApplied {
			return err
		}
		if key := d.v3.heldCreation(before); key != "" {
			// A set-aside record keeps its place (registry_v3_set_aside.go).
			// The edit changed only the state in memory; reading the
			// files again undoes it.
			out = registration.Change{Outcome: registration.OutcomeConflict, Reason: "set_aside"}
			return errors.Join(errRegistrySetAside, d.v3.readLocked(ctx, nil))
		}
		if turnOn := effects.turnOn; turnOn != nil && turnOn.clearMask != nil {
			// Lifecycle state or compatible facet holds protect the engine
			// until the final index is saved. An enabled index may need only
			// the mask write.
			if turnOn.maskOnly {
				d.invalidateInventoryRegistry()
			}
			if err := turnOn.clearMask(); err != nil {
				return err
			}
			changed = true
			if turnOn.maskOnly {
				return nil
			}
		}
		indexSaved, err := d.v3.persistWithIndexReceiptLocked(ctx, next)
		if indexSaved {
			for _, removal := range effects.hostRemovals {
				if removal != nil {
					removal.committed = true
				}
			}
		}
		if indexSaved && err == nil && len(previousHosts) != 0 {
			// The same CAS owns both projections and has read back its
			// committed program. The serving-view owner verifies the route.
			if current, readErr := d.v3.projectProgramProviders(ctx, effects.hostCarryKey); readErr == nil {
				provider.recordHostReplacements(ctx, previousHosts, current)
				if out.Reason == standingKeepCarried {
					provider.recordStandingCarry(previousHosts, current)
				}
			}
		}
		// Carry only this exact grouped lineage. A failed projection after
		// the durable index still returns unavailable and asks no question.
		if replacement := effects.replacement; indexSaved && out.Revision != "" && replacement != nil && replacement.previous != "" && d.groupedReplaceRevisions[replacement.key] == replacement.previous {
			d.groupedReplaceRevisions[replacement.key] = out.Revision
			replacement.grouped = true
		}
		if err != nil {
			return err
		}
		return d.projectApplicationV3Locked(legacyRows)
	})
	if errors.Is(err, errRegistrySetAside) {
		return out
	}
	if err != nil {
		// The exact index save advanced this member while the caller's result
		// stays unavailable. Only the grouped worker needs to recheck it.
		recheckGrouped = effects.replacement != nil && effects.replacement.grouped
		return registration.Change{Outcome: registration.OutcomeUnavailable, Reason: "persistence"}
	}
	if out.Outcome == registration.OutcomeApplied {
		changed = true
	}
	return out
}

// publishProgramRegistration accepts only the receiving adapter's evidence.
// A request supplies a spec; its state, source and clocks never cross that seam.
// It is an operator's registration, made on the person's action: one pending
// approval asks the person to keep it.
func (d *applicationDirectory) publishProgramRegistration(ctx context.Context, expected string, create bool, candidate registration.Registration, image *applicationV3Source, declaredBy string) registration.Change {
	return d.publishProgramRegistrationReview(ctx, expected, create, candidate, image, declaredBy, false)
}

// deferQuestion leaves the Keep question unasked: a registration another
// program made, which waits for the person's review in the Panel (VISION
// 2026-10-06, amended 2026-11-10), and the service's captured group review,
// which binds the freshly committed revision to its actual person answer.
func (d *applicationDirectory) publishProgramRegistrationReview(ctx context.Context, expected string, create bool, candidate registration.Registration, image *applicationV3Source, declaredBy string, deferQuestion bool) registration.Change {
	var p *runtimeProviders
	if d != nil {
		p = d.hostBindingOwner.Load()
	}
	release, open := p.lockRegistrationEdit(ctx)
	if !open {
		return registration.Change{Outcome: registration.OutcomeUnavailable, Reason: "registration_owner"}
	}
	return d.publishProgramRegistrationFromOperator(ctx, p, release, expected, create, candidate, image, declaredBy, programRegistrationReview{deferQuestion: deferQuestion})
}

const currentRecipeImage = "unchanged"

type programRegistrationReview struct {
	deferQuestion      bool
	missingPanelReview bool
	authorizeUnchanged func() bool
}

func (d *applicationDirectory) publishProgramRegistrationFromOperator(ctx context.Context, p *runtimeProviders, releaseFence func(), expected string, create bool, candidate registration.Registration, image *applicationV3Source, declaredBy string, review programRegistrationReview) registration.Change {
	var effects programRegistrationEffects
	if !create {
		effects.hostCarryKey = candidate.Key
	}
	replacement := groupedProgramReplacement{key: candidate.Key, previous: expected}
	if !create && !review.deferQuestion && candidate.State == registration.StatePendingApproval {
		effects.replacement = &replacement
	}
	edit := programRegistrationEdit(expected, create, candidate, image, declaredBy, review.missingPanelReview, false, p)
	askUnchanged := false
	out := d.editProgramRegistrationWithEffects(ctx, releaseFence, effects, func(s *applicationV3Registrations, next map[string]applicationV3Registration) (registration.Change, error) {
		change, err := edit(s, next)
		askUnchanged = false
		if err == nil && change.Outcome == registration.OutcomeConflict && change.Reason == currentRecipeImage &&
			review.authorizeUnchanged != nil {
			old, _, mark, pending := s.programSelfEntryLocked(candidate.Key)
			askUnchanged = pending && old.State == registration.StatePendingApproval && mark.Question == ""
		}
		return change, err
	})
	if out.Outcome == registration.OutcomeConflict && out.Reason == currentRecipeImage {
		if askUnchanged {
			if !review.authorizeUnchanged() {
				return registration.Change{Outcome: registration.OutcomeForbidden, Revision: out.Revision, Reason: "approval:panel_review"}
			}
			return d.askUnchangedProgramReview(ctx, programReviewQuestion{
				key: candidate.Key, revision: out.Revision, image: *image,
				verification: candidate.Verification, verificationReason: candidate.VerificationReason,
			})
		}
		out.Outcome = registration.OutcomeApplied
		return out
	}
	if out.Outcome == registration.OutcomeApplied && out.Reason == standingKeepCarried {
		out.Reason = ""
		return out
	}
	if out.Outcome == registration.OutcomeApplied && candidate.State == registration.StatePendingApproval {
		out.Reason = "approval:pending"
		if d.askKeep != nil && !review.deferQuestion {
			if !create && d.reviewProgramReplacement != nil {
				owned, err := d.reviewProgramReplacement(candidate.Key, expected, out.Revision, replacement.grouped)
				if owned {
					if err != nil {
						out.Reason = "approval:unavailable"
					}
					return out
				}
			}
			if err := d.askKeep("program:" + candidate.Key); err != nil {
				out.Reason = "approval:unavailable"
			}
		}
	}
	return out
}

// askUnchangedProgramReview admits a question after the no-write transaction.
// The keeper can pin only the revision and image that the caller reviewed.
func (d *applicationDirectory) askUnchangedProgramReview(ctx context.Context, target programReviewQuestion) registration.Change {
	if ctx.Err() != nil || d.askKeepForReview == nil || d.askKeepForReview(ctx, target) != nil {
		return registration.Change{Outcome: registration.OutcomeUnavailable, Revision: target.revision, Reason: "approval:unavailable"}
	}
	return registration.Change{Outcome: registration.OutcomeApplied, Revision: target.revision, Reason: "approval:pending"}
}

// programRegistrationEdit stages the native registration in the caller's
// registry transaction. Only an already answered grouped review may commit an
// exact previously pending image as part of its Keep.
func programRegistrationEdit(expected string, create bool, candidate registration.Registration, image *applicationV3Source, declaredBy string, missingPanelReview, groupedKeep bool, p *runtimeProviders) func(*applicationV3Registrations, map[string]applicationV3Registration) (registration.Change, error) {
	needsKeep := candidate.State == registration.StatePendingApproval
	return func(s *applicationV3Registrations, next map[string]applicationV3Registration) (registration.Change, error) {
		keep, carried := needsKeep, false
		if reason := registrationSpecValid(candidate.Spec); reason != "" {
			return registration.Change{Outcome: registration.OutcomeInvalid, Reason: reason}, nil
		}
		old, exists := s.programRecord(candidate.Key)
		if s.programApprovals[candidate.Key].Removing {
			return registration.Change{Outcome: registration.OutcomeConflict, Reason: "removing"}, nil
		}
		if create && exists {
			return registration.Change{Outcome: registration.OutcomeConflict, Revision: old.Revision, Reason: "registration"}, nil
		}
		if !create && (!exists || expected == "" || old.Revision != expected) {
			return registration.Change{Outcome: registration.OutcomeConflict, Revision: old.Revision, Reason: "revision"}, nil
		}
		if missingPanelReview && outsideProviderNeedsPanelReview(old, s.programSources[candidate.Key], image) {
			return registration.Change{Outcome: registration.OutcomeForbidden, Revision: old.Revision, Reason: "approval:panel_review"}, nil
		}
		if _, opaque := s.legacyPrograms[candidate.Key]; opaque {
			return registration.Change{Outcome: registration.OutcomeUnavailable, Reason: errRegistrationEncodedSize.Error()}, nil
		}
		// Replace can remove an old facet omitted from the requested spec.
		if !p.hostFacetsAvailableLocked(old.Spec) || !p.hostFacetsAvailableLocked(candidate.Spec) {
			return registration.Change{Outcome: registration.OutcomeConflict, Revision: old.Revision, Reason: "retiring"}, nil
		}
		if !groupedKeep && !create && image != nil && image.ImageSHA256 != "" && *image == s.programSources[candidate.Key] &&
			old.Verification == candidate.Verification && old.VerificationReason == candidate.VerificationReason &&
			reflect.DeepEqual(old.Spec, candidate.Spec) {
			// The existing approval and revision are current. Leave storage
			// unchanged and return the same receipt after releasing the CAS.
			return registration.Change{Outcome: registration.OutcomeConflict, Revision: old.Revision, Reason: currentRecipeImage}, nil
		}
		for key, v := range s.programs {
			if key == candidate.Key {
				continue
			}
			for _, f := range registrationReferences(candidate.Spec) {
				if registrationHasFacet(v.Spec, f) {
					return registration.Change{Outcome: registration.OutcomeConflict, Reason: "facet:name"}, nil
				}
			}
		}
		if !exists && len(s.programs)+len(s.legacyPrograms) >= registrationMaximumPrograms {
			return registration.Change{Outcome: registration.OutcomeUnavailable, Reason: "bound:registrations"}, nil
		}
		served := s.lastServed(candidate.Key, old, exists)
		if exists {
			for _, facet := range registrationReferences(old.Spec) {
				source := registrationFacetSourceOf(s, candidate.Key, facet)
				if registrationProtectedSource(source) && !reflect.DeepEqual(registrationFacetValue(old.Spec, facet), registrationFacetValue(candidate.Spec, facet)) {
					return registration.Change{Outcome: registration.OutcomeConflict, Reason: "source:" + source.String()}, nil
				}
			}
			candidate.State = old.State
			if needsKeep && old.State != registration.StateDisabled {
				candidate.State = registration.StatePendingApproval
			}
			if old.Source == registration.SourceSelfRegistration {
				candidate.State = registration.StatePendingApproval
			}
			if needsKeep {
				if why := s.standingKeepCarries(p, candidate.Key, declaredBy, old, candidate.Spec, image); why == "" {
					candidate.State, keep, carried = old.State, false, true
				} else if p != nil && p.report != nil {
					p.report(fmt.Errorf("registration: %s waits for the person's Keep: %s", candidate.Key, why))
				}
			}
		}
		// Application facets enter only through independently held manifest custody.
		// The native application receiver publishes its payload and this same index.
		for _, f := range candidate.Spec.Applications {
			e, ok := next[f.Name]
			if ok && !e.servesApplication(f.Name) {
				return registration.Change{Outcome: registration.OutcomeConflict, Reason: "facet:name"}, nil
			}
			if !ok || e.FileRevision == "" {
				return registration.Change{Outcome: registration.OutcomeUnsupported, Reason: "unsupported:not_implemented"}, nil
			}
		}
		generation, err := applicationToken()
		if err != nil {
			return registration.Change{}, err
		}
		revision, err := applicationToken()
		if err != nil {
			return registration.Change{}, err
		}
		candidate.Epoch = generation
		candidate.Revision = revision
		candidate.Applications = []registration.ApplicationReading{}
		candidate.Described = []registration.ServiceState{}
		candidate.Checks = nil
		conditions := map[registration.FacetReference]registrationFacetCondition{}
		for _, facet := range registrationReferences(candidate.Spec) {
			condition := registrationFacetCondition{Disabled: candidate.State == registration.StateDisabled, Pending: candidate.State == registration.StatePendingApproval}
			if exists {
				condition = registrationConditionOf(s, candidate.Key, facet)
			}
			if keep {
				condition.Pending = true
			}
			conditions[facet] = condition
		}
		s.programs = maps.Clone(s.programs)
		s.programs[candidate.Key] = candidate
		s.programFacetConditions[candidate.Key] = conditions
		if keep {
			s.programApprovals[candidate.Key] = registrationProgramApproval{Pending: true}
		}
		if carried {
			// The person's Keep names the new epoch (standingKeepCarries); an
			// installer-held core record stays without one.
			if approval := s.programApprovals[candidate.Key]; approval.KeptGeneration != "" {
				approval.KeptGeneration = candidate.Epoch
				s.programApprovals[candidate.Key] = approval
			}
		}
		// The registration that served keeps serving while this change waits,
		// for the same program image only.
		priorImage := s.programSources[candidate.Key]
		sameImage := image == nil || image.FileKey == served.ServedImage &&
			(priorImage.ImageSHA256 == "" || image.ImageSHA256 == priorImage.ImageSHA256)
		if candidate.State == registration.StatePendingApproval && served.Served != "" && sameImage {
			approval := s.programApprovals[candidate.Key]
			approval.Served, approval.ServedImage, approval.ServedBy = served.Served, served.ServedImage, served.ServedBy
			s.programApprovals[candidate.Key] = approval
		}
		facetSources := map[registration.FacetReference]registration.Source{}
		for _, facet := range registrationReferences(candidate.Spec) {
			source := candidate.Source
			if exists {
				oldSource := registrationFacetSourceOf(s, candidate.Key, facet)
				if registrationProtectedSource(oldSource) {
					source = oldSource
				}
			}
			facetSources[facet] = source
		}
		s.programFacetSources[candidate.Key] = facetSources
		digests := map[registration.FacetReference]string{}
		for facet, source := range facetSources {
			if registrationProtectedSource(source) {
				digests[facet] = s.programFacetDigests[candidate.Key][facet]
			}
		}
		s.programFacetDigests[candidate.Key] = digests
		s.programDeclarers[candidate.Key] = declaredBy
		delete(s.programCompatibility, candidate.Key)
		delete(s.programInputDigests, candidate.Key)
		if image != nil && !carried {
			// A carried Keep stays with the held source, the same image.
			s.keepProgramSource(candidate.Key, *image)
		}
		for _, f := range candidate.Spec.Applications {
			e := next[f.Name]
			e.Revision = revision
			next[f.Name] = e
		}
		if carried {
			return registration.Change{Outcome: registration.OutcomeApplied, Revision: revision, Reason: standingKeepCarried}, nil
		}
		return registration.Change{Outcome: registration.OutcomeApplied, Revision: revision}, nil
	}
}

// standingKeepCarried marks, between programRegistrationEdit and its
// publisher, an edit whose Keep carried; the publisher asks nothing and
// returns no reason.
const standingKeepCarried = "kept"

func outsideProviderNeedsPanelReview(old registration.Registration, prior applicationV3Source, image *applicationV3Source) bool {
	if old.Verification == registration.VerificationChanged {
		return true
	}
	if image == nil || prior.FileKey == "" {
		return false
	}
	return prior.FileKey != image.FileKey || prior.Code != image.Code || prior.Proof != image.Proof ||
		prior.ImageSHA256 != "" && prior.ImageSHA256 != image.ImageSHA256 ||
		prior.Proof == identity.ProofUnsigned && prior.ImageSHA256 == ""
}

func (d *applicationDirectory) changeProgramFacet(ctx context.Context, expected string, facet registration.FacetReference, enabled *bool) registration.Change {
	var p *runtimeProviders
	if d != nil {
		p = d.hostBindingOwner.Load()
	}
	release, open := p.lockRegistrationEdit(ctx)
	if !open {
		return registration.Change{Outcome: registration.OutcomeUnavailable, Reason: "registration_owner"}
	}
	return d.changeProgramFacetWithRetirement(ctx, p, release, expected, facet, enabled, nil, "", nil)
}

func (s *applicationV3Registrations) programFacetEdit(expected string, facet registration.FacetReference, enabled *bool) (string, registration.Registration, registration.Change) {
	for key, v := range s.programs {
		if !registrationHasFacet(v.Spec, facet) {
			continue
		}
		if v.Revision != expected {
			return "", v, registration.Change{Outcome: registration.OutcomeConflict, Revision: v.Revision, Reason: "revision"}
		}
		if s.programApprovals[key].Removing {
			return "", v, registration.Change{Outcome: registration.OutcomeConflict, Revision: v.Revision, Reason: "removing"}
		}
		if enabled != nil && *enabled && s.programPending(key, v) {
			return "", v, registration.Change{Outcome: registration.OutcomeForbidden, Reason: "approval", Refusal: &rights.RefusalDetail{Source: rights.RefusalSourceRights, Decision: rights.RefusalDecisionPersonOnly, Ask: rights.RefusalAskAvailable, Action: ActionProviderManage}}
		}
		if enabled == nil {
			if source := registrationFacetSourceOf(s, key, facet); registrationProtectedSource(source) {
				return "", v, registration.Change{Outcome: registration.OutcomeConflict, Revision: v.Revision, Reason: "source:" + source.String()}
			}
			if len(s.removals) >= 64 {
				return "", v, registration.Change{Outcome: registration.OutcomeUnavailable, Reason: "bound:removals"}
			}
		}
		return key, v, registration.Change{Outcome: registration.OutcomeApplied}
	}
	return "", registration.Registration{}, registration.Change{Outcome: registration.OutcomeNotFound, Reason: "facet"}
}

func (d *applicationDirectory) checkProgramHostRemoval(ctx context.Context, expected string, facet registration.FacetReference) (string, string, registration.Change) {
	if expected == "" || !providerName.MatchString(facet.Name) || !facet.Kind.Known() {
		return "", "", registration.Change{Outcome: registration.OutcomeInvalid, Reason: "facet_or_revision"}
	}
	unavailable := registration.Change{Outcome: registration.OutcomeUnavailable, Reason: "registration_owner"}
	if !d.lock(ctx) {
		return "", "", unavailable
	}
	defer d.releaseDirectoryLock()
	if d.v3 == nil {
		return "", "", unavailable
	}
	var key, revision string
	var out registration.Change
	if err := d.withRegistrationReadLocked(ctx, func(map[string]legacy.ApplicationDescriptor) error {
		key, _, out = d.v3.programFacetEdit(expected, facet, nil)
		revision = d.v3.revision
		return nil
	}); err != nil {
		return "", "", unavailable
	}
	return key, revision, out
}

func (d *applicationDirectory) changeProgramFacetWithRetirement(ctx context.Context, p *runtimeProviders, releaseFence func(), expected string, facet registration.FacetReference, enabled *bool, retirement *hostRemoval, registryRevision string, turnOn func() error) registration.Change {
	if expected == "" || !providerName.MatchString(facet.Name) || !facet.Kind.Known() {
		if releaseFence != nil {
			releaseFence()
		}
		return registration.Change{Outcome: registration.OutcomeInvalid, Reason: "facet_or_revision"}
	}
	effects := programRegistrationEffects{hostRemovals: []*hostRemoval{retirement}}
	if turnOn != nil {
		effects.turnOn = &programRegistrationTurnOn{}
	}
	return d.editProgramRegistrationWithEffects(ctx, releaseFence, effects, func(s *applicationV3Registrations, next map[string]applicationV3Registration) (registration.Change, error) {
		key, v, check := s.programFacetEdit(expected, facet, enabled)
		if check.Outcome != registration.OutcomeApplied {
			return check, nil
		}
		if registryRevision != "" && s.revision != registryRevision {
			return registration.Change{Outcome: registration.OutcomeConflict, Revision: v.Revision, Reason: "revision"}, nil
		}
		// SetEnabled changes every sibling. Remove changes the named facet.
		if enabled != nil && !p.hostFacetsAvailableLocked(v.Spec) ||
			enabled == nil && !p.admitsHostRemovalOwnerLocked(facet.Name, retirement) {
			return registration.Change{Outcome: registration.OutcomeConflict, Revision: v.Revision, Reason: "retiring"}, nil
		}
		if turnOn != nil && enabled != nil && *enabled {
			if err := providerAdmit(ctx, turnOn); err != nil {
				return registration.Change{}, err
			}
			var err error
			*effects.turnOn, err = p.registrationTurnOn(ctx, v.Spec, turnOn)
			if err != nil {
				return registration.Change{}, err
			}
			if effects.turnOn.clearMask != nil && v.State == registration.StateEnabled {
				if !slices.ContainsFunc(registrationReferences(v.Spec), func(ref registration.FacetReference) bool {
					return registrationConditionOf(s, key, ref).Disabled
				}) {
					effects.turnOn.maskOnly = true
					return registration.Change{Outcome: registration.OutcomeApplied, Revision: v.Revision}, nil
				}
				if err := effects.turnOn.holdMaskedFacets(ctx, s, key, v); err != nil {
					return registration.Change{}, err
				}
			}
		}
		revision, err := applicationToken()
		if err != nil {
			return registration.Change{}, err
		}
		v.Revision = revision
		out := registration.Change{Outcome: registration.OutcomeApplied, Revision: revision}
		if enabled != nil {
			for _, app := range v.Spec.Applications {
				if !next[app.Name].servesApplication(app.Name) {
					return registration.Change{Outcome: registration.OutcomeConflict, Reason: "facet:name"}, nil
				}
			}
			v.State = registration.StateDisabled
			if *enabled {
				v.State = registration.StateEnabled
			}
			conditions := maps.Clone(s.programFacetConditions[key])
			if conditions == nil {
				conditions = map[registration.FacetReference]registrationFacetCondition{}
			}
			for _, ref := range registrationReferences(v.Spec) {
				condition := registrationConditionOf(s, key, ref)
				condition.Disabled = !*enabled
				conditions[ref] = condition
			}
			s.programFacetConditions[key] = conditions
		} else {
			switch facet.Kind {
			case registration.FacetKindProvider:
				v.Spec.Providers = slices.DeleteFunc(slices.Clone(v.Spec.Providers), func(f registration.ProviderFacet) bool { return f.Name == facet.Name })
			case registration.FacetKindHost:
				v.Spec.Servers = slices.DeleteFunc(slices.Clone(v.Spec.Servers), func(f registration.ServerFacet) bool { return f.Name == facet.Name })
			case registration.FacetKindRemote:
				v.Spec.Remotes = slices.DeleteFunc(slices.Clone(v.Spec.Remotes), func(f registration.RemoteFacet) bool { return f.Name == facet.Name })
			case registration.FacetKindApplication:
				v.Spec.Applications = slices.DeleteFunc(slices.Clone(v.Spec.Applications), func(f registration.ApplicationFacet) bool { return f.Name == facet.Name })
				delete(next, facet.Name)
			}
			id, err := applicationToken()
			if err != nil {
				return registration.Change{}, err
			}
			receipt := registration.RemovalReceipt{ID: id, Facet: facet, Revision: revision, Accepted: registrationTime(d.now()), Cleanup: []registration.Cleanup{{Owner: "abstraction.facade", State: registration.CleanupStatePending, Reason: "unsupported:not_implemented"}, {Owner: "abstraction.rights", State: registration.CleanupStatePending, Reason: "unsupported:not_implemented"}, {Owner: "abstraction.asks", State: registration.CleanupStatePending, Reason: "unsupported:not_implemented"}}}
			s.removals = append(slices.Clone(s.removals), receipt)
			out.Removal = &receipt
		}
		s.programs = maps.Clone(s.programs)
		if registrationFacetCount(v.Spec) == 0 {
			delete(s.programs, key)
		} else {
			s.programs[key] = v
		}
		for _, f := range v.Spec.Applications {
			if e, ok := next[f.Name]; ok {
				e.Revision = revision
				if enabled != nil {
					if *enabled {
						e.State = "enabled"
					} else {
						e.State = "disabled"
					}
				}
				next[f.Name] = e
			}
		}
		return out, nil
	})
}

var errRegistrationEncodedSize = errors.New("unsupported:encoded_size")

func (d *applicationDirectory) programRegistrations(ctx context.Context) ([]registration.Registration, []registration.RemovalReceipt, map[string]string, string, <-chan struct{}, error) {
	return d.programRegistrationsFor(ctx, false)
}

func (d *applicationDirectory) programRegistrationsFor(ctx context.Context, allowUnadmitted bool) ([]registration.Registration, []registration.RemovalReceipt, map[string]string, string, <-chan struct{}, error) {
	var describe registrationProgramDescriptions
	records, removals, declarers, revision, changed, err := func() ([]registration.Registration, []registration.RemovalReceipt, map[string]string, string, <-chan struct{}, error) {
		if d == nil || !d.lock(ctx) {
			return nil, nil, nil, "", nil, errors.New("registration owner")
		}
		defer d.unlock()
		if d.v3 == nil {
			return nil, nil, nil, "", d.changed, errors.New("registration owner")
		}
		describe = d.v3.describe
		var records []registration.Registration
		err := d.withRegistrationReadLocked(ctx, func(map[string]legacy.ApplicationDescriptor) error {
			if !allowUnadmitted && len(d.v3.legacyPrograms) > 0 {
				return errRegistrationEncodedSize
			}
			d.expireLocked()
			for _, key := range slices.Sorted(maps.Keys(d.v3.programs)) {
				v := d.v3.programs[key]
				b, err := registrationEncoded(registration.EncodeRegistration, &v)
				if err != nil {
					return err
				}
				copy, err := registration.DecodeRegistration(b)
				if err != nil {
					return err
				}
				copy.Applications = []registration.ApplicationReading{}
				for _, facet := range copy.Spec.Applications {
					reading := registration.ApplicationReading{Name: facet.Name, ManifestDigest: d.v3.files[facet.Name].Digest, Instances: []legacy.ApplicationInstance{}, OwnedInstances: []string{}}
					for _, lease := range d.instances {
						if lease.application == facet.Name {
							instance := lease.value
							instance.Interfaces = slices.Clone(instance.Interfaces)
							instance.Contexts = slices.Clone(instance.Contexts)
							reading.Instances = append(reading.Instances, instance)
						}
					}
					sort.Slice(reading.Instances, func(i, j int) bool { return reading.Instances[i].Instance < reading.Instances[j].Instance })
					copy.Applications = append(copy.Applications, reading)
				}
				records = append(records, *copy)
			}
			return nil
		})
		return records, slices.Clone(d.v3.removals), maps.Clone(d.v3.programDeclarers), d.v3.revision, d.changed, err
	}()
	// Supervisor observation re-enters the directory's current binding reader.
	// Release the directory lock before taking the provider holder lock.
	if err == nil && describe != nil {
		records = describe(ctx, records)
	}
	return records, removals, declarers, revision, changed, err
}

func (d *applicationDirectory) programProviderSnapshot(ctx context.Context) ([]providerFile, []registration.RemovalReceipt, string, error) {
	files, removals, revision, _, err := d.programProviderSnapshotWithHolds(ctx, false)
	return files, removals, revision, err
}

func (d *applicationDirectory) programProviderSnapshotWithHolds(ctx context.Context, freshHolds bool) ([]providerFile, []registration.RemovalReceipt, string, registryHolds, error) {
	if d == nil || !d.lock(ctx) {
		return nil, nil, "", registryHolds{}, errors.New("registration owner")
	}
	// The provider can hold its own mutex here. This projection refreshes
	// registry data and never changes agent self marks. Leave deferred
	// retirements to the directory edit that owns them.
	defer d.releaseDirectoryLock()
	files, removals, revision, err := d.programProviderSnapshotLockedObserved(ctx, freshHolds)
	if err != nil || d.v3 == nil {
		return files, removals, revision, registryHolds{}, err
	}
	// Holds are replaced as a snapshot, with no later mutation of its maps.
	return files, removals, revision, d.v3.holds, nil
}

func (d *applicationDirectory) programProviderSnapshotLocked(ctx context.Context) ([]providerFile, []registration.RemovalReceipt, string, error) {
	return d.programProviderSnapshotLockedObserved(ctx, false)
}

func (d *applicationDirectory) programProviderSnapshotLockedObserved(ctx context.Context, freshHolds bool) ([]providerFile, []registration.RemovalReceipt, string, error) {
	if d.v3 == nil {
		return nil, nil, "", nil
	}
	var files []providerFile
	err := d.withRegistrationReadLocked(ctx, func(map[string]legacy.ApplicationDescriptor) error {
		if freshHolds {
			d.v3.loadHoldsLocked()
		}
		var err error
		files, err = d.v3.programProviderFilesLocked(ctx)
		return err
	})
	return files, slices.Clone(d.v3.removals), d.v3.revision, err
}

// programProviderProjectionLocked reads from the active registration transaction.
func (d *applicationDirectory) programProviderProjectionLocked(ctx context.Context) (providerRegistryProjection, error) {
	view := providerRegistryProjection{applicationHosts: d.localEngineHosts.files()}
	if d.v3 == nil {
		return view, nil
	}
	s := d.v3
	s.loadHoldsLocked()
	canonical, err := s.programProviderFilesLocked(ctx)
	view.canonical, view.removals, view.revision, view.holds = canonical, s.removals, s.revision, s.holds
	return view, err
}

func (s *applicationV3Registrations) programProviderFilesLocked(ctx context.Context) ([]providerFile, error) {
	files := []providerFile{}
	seen := map[string]bool{}
	for _, key := range s.programKeys() {
		projected, err := s.projectProgramProviders(ctx, key)
		if err != nil {
			return nil, err
		}
		for _, file := range projected {
			if seen[file.Declaration.Name] {
				continue
			}
			seen[file.Declaration.Name] = true
			files = append(files, file)
		}
	}
	return files, nil
}

func (s *applicationV3Registrations) explicitLegacyOperatorFacet(key string, ref registration.FacetReference) bool {
	digest, exists := s.programFacetDigests[key][ref]
	return exists && digest == "" && registrationFacetSourceOf(s, key, ref) == registration.SourceOperator
}

// projectProgramProviders is the Registry owner's projection of one program.
// A serving predecessor is attached while the listed version waits for Keep.
func (s *applicationV3Registrations) projectProgramProviders(ctx context.Context, key string) ([]providerFile, error) {
	return s.programProviderProjection(ctx, key, true)
}

func (s *applicationV3Registrations) programProviderProjection(ctx context.Context, key string, predecessor bool) ([]providerFile, error) {
	record, found := s.programRecord(key)
	if !found {
		return nil, nil
	}
	if _, opaque := s.legacyPrograms[key]; opaque {
		spec, err := s.programSpec(ctx, key, s.entries)
		if err != nil {
			return nil, err
		}
		record.Spec = spec
	}
	projected := registrationProviderFiles(record)
	hasProviderImage := s.programSources[key].FileKey != ""
	approval := s.programApprovals[key]
	for i := range projected {
		kind := registration.FacetKindProvider
		if projected[i].Declaration.host() {
			kind = registration.FacetKindHost
		}
		if projected[i].Declaration.remote() {
			kind = registration.FacetKindRemote
		}
		ref := registration.FacetReference{Kind: kind, Name: projected[i].Declaration.Name}
		projected[i].registrationSource = registrationFacetSourceOf(s, key, ref)
		projected[i].Source = registrationSourceWord(projected[i].registrationSource)
		condition := registrationConditionOf(s, key, ref)
		projected[i].Disabled = projected[i].Disabled || condition.Disabled || condition.Pending || approval.Pending
		projected[i].disabledWhy = registrationDisabledWhy(record, condition.Pending || approval.Pending)
		if condition.Disabled {
			projected[i].disabledWhy = registrationDisabledReason
		}
		projected[i].listProgramChanged = kind == registration.FacetKindProvider && projected[i].Source == declarationSourceInstallation &&
			record.State == registration.StateEnabled && record.Verification == registration.VerificationChanged && hasProviderImage &&
			!condition.Disabled && !condition.Pending && !approval.Pending && !approval.Removing
		projected[i].noSavedImage = windowsLocalProviderProgram(projected[i].Declaration) && !hasProviderImage
		if !projected[i].Disabled && projected[i].noSavedImage {
			projected[i].Disabled = true
			projected[i].disabledWhy = programUnverifiedReason
		}
	}
	for _, legacy := range s.programCompatibility[key] {
		if legacy.Declaration.remote() && registrationHasFacet(record.Spec, registration.FacetReference{Kind: registration.FacetKindRemote, Name: legacy.Declaration.Name}) {
			ref := registration.FacetReference{Kind: registration.FacetKindRemote, Name: legacy.Declaration.Name}
			condition := registrationConditionOf(s, key, ref)
			legacy.Generation = record.Epoch
			legacy.registrationSource = registrationFacetSourceOf(s, key, ref)
			legacy.Source = registrationSourceWord(legacy.registrationSource)
			legacy.Disabled = condition.Disabled || record.State != registration.StateEnabled || record.Verification == registration.VerificationMissing || record.Verification == registration.VerificationChanged
			legacy.disabledWhy = registrationDisabledWhy(record, false)
			if condition.Disabled {
				legacy.disabledWhy = registrationDisabledReason
			}
			legacy.RegistrationKey = record.Key
			legacy.explicitOperator = s.explicitLegacyOperatorFacet(key, ref)
			projected = append(projected, legacy)
			continue
		}
		for i := range projected {
			if projected[i].Declaration.Name == legacy.Declaration.Name && projected[i].Declaration.role() == legacy.Declaration.role() {
				facet := projected[i].ProviderFacet
				state := projected[i]
				legacy.Generation = record.Epoch
				legacy.Source = state.Source
				legacy.registrationSource = state.registrationSource
				legacy.Disabled = state.Disabled
				legacy.disabledWhy = state.disabledWhy
				legacy.noSavedImage = state.noSavedImage
				legacy.listProgramChanged = state.listProgramChanged
				legacy.ProviderFacet = facet
				legacy.RegistrationKey = record.Key
				legacy.explicitOperator = s.explicitLegacyOperatorFacet(key, legacyProviderFacet(legacy))
				projected[i] = legacy
				break
			}
		}
	}
	if approval.Removing {
		for i := range projected {
			facet := legacyProviderFacet(projected[i])
			if record.State == registration.StatePendingApproval || registrationConditionOf(s, key, facet).Pending {
				projected[i].Disabled = true
				projected[i].disabledWhy = "removing"
			}
		}
	}
	// A waiting change lists as declared, and serving uses the
	// registration that served before it (servingView).
	if served, ok := s.servedWhilePending(key, record); predecessor && ok {
		serving := s.servedFiles(key, served, projected)
		for i := range projected {
			if projected[i].noSavedImage || registrationConditionOf(s, key, legacyProviderFacet(projected[i])).Disabled {
				continue
			}
			for j := range serving {
				if serving[j].Declaration.Name == projected[i].Declaration.Name {
					projected[i].serving = &serving[j]
				}
			}
		}
	}
	for i, file := range projected {
		if file.DeclaredBy == "" && !slices.ContainsFunc(s.programCompatibility[key], func(original providerFile) bool {
			return original.Declaration.Name == file.Declaration.Name && original.Declaration.role() == file.Declaration.role()
		}) {
			projected[i].DeclaredBy = s.programDeclarers[key]
		}
	}
	return projected, nil
}

func (d *applicationDirectory) programImage(ctx context.Context, key string) (*applicationV3Source, string, error) {
	if d == nil || !d.lock(ctx) {
		return nil, "", errors.New("registration owner")
	}
	defer d.unlock()
	if d.v3 == nil {
		return nil, "", errors.New("registration owner")
	}
	var image *applicationV3Source
	var revision string
	err := d.withRegistrationReadLocked(ctx, func(map[string]legacy.ApplicationDescriptor) error {
		if source, ok := d.v3.programSources[key]; ok {
			copy := source
			image = &copy
		}
		v, _ := d.v3.programRecord(key)
		revision = v.Revision
		return nil
	})
	return image, revision, err
}
