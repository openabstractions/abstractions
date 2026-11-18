package main

import (
	"context"
	"errors"
	"reflect"
	"slices"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	hostdeclaration "github.com/openabstractions/abstraction-provider-modelhost/go/declaration"
)

func legacyProviderFacet(file providerFile) registration.FacetReference {
	kind := registration.FacetKindProvider
	if file.Declaration.host() {
		kind = registration.FacetKindHost
	}
	if file.Declaration.remote() {
		kind = registration.FacetKindRemote
	}
	return registration.FacetReference{Kind: kind, Name: file.Declaration.Name}
}

// Once the existing registration directory owns a program, old receiving
// methods edit that same index. Original declaration files remain migration
// inputs, never a competing publication point for these receiving mutations.
func (p *runtimeProviders) editCanonicalLegacy(ctx context.Context, operation, expected, name string, file providerFile, admit func() error, mutate providerMutation, binding *string, retirement *hostRemoval) (wire.DeclarationChange, bool) {
	if p.registrationDirectory == nil {
		return wire.DeclarationChange{}, false
	}
	d := p.registrationDirectory()
	if d == nil {
		return wire.DeclarationChange{}, false
	}
	if !d.lock(ctx) {
		return wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeUnavailable}, true
	}
	ready := d.v3 != nil
	d.unlock()
	if !ready {
		return wire.DeclarationChange{}, false
	}
	if mutate != nil {
		return wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeUnavailable, Reason: "unsupported:not_implemented"}, true
	}
	if operation == "remove" {
		p.forgetProducts()
	}
	p.productDeclarationsContext(ctx)
	p.mu.Lock()
	if err := providerAdmit(ctx, admit); err != nil {
		out := p.editFailureLocked(err)
		p.mu.Unlock()
		return out, true
	}
	if p.closingLocked() {
		p.mu.Unlock()
		return wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeUnavailable}, true
	}
	_, _, before, err := d.programProviderSnapshot(ctx)
	var evidence providerReadEvidence
	files, revision, disabledNames, readErr := p.readWithDisabledObserved(true, &evidence)
	_, _, after, lastErr := d.programProviderSnapshot(ctx)
	refuse := func(outcome wire.DeclarationEditOutcome, reason string) (wire.DeclarationChange, bool) {
		p.mu.Unlock()
		return wire.DeclarationChange{Outcome: outcome, Revision: revision, Reason: reason}, true
	}
	if err != nil || readErr != nil || lastErr != nil {
		return refuse(wire.DeclarationEditOutcomeUnavailable, "registration_owner")
	}
	if before != after || expected != revision {
		return refuse(wire.DeclarationEditOutcomeConflict, "revision")
	}
	if p.retiring[name] != nil || p.hostRemovalPendingLocked(name) {
		return refuse(wire.DeclarationEditOutcomeConflict, "retiring")
	}
	selected := slices.IndexFunc(files, func(v providerFile) bool { return v.Declaration.Name == name })
	if operation == "add" {
		if selected >= 0 && !files[selected].Disabled {
			return refuse(wire.DeclarationEditOutcomeConflict, "name")
		}
		if selected < 0 && len(files) >= maxProviders {
			return refuse(wire.DeclarationEditOutcomeInvalid, "declarations")
		}
	} else {
		// A disabled operator declaration stays withdrawable: its registration
		// reads as disabled while its program is missing or changed, turned
		// off or pending, and the person removes exactly such leftovers. A
		// disabled product or installation name is already withdrawn.
		inert := selected >= 0 && files[selected].Disabled && !(operation == "remove" && files[selected].Source == declarationSourceOperator)
		if selected < 0 || inert {
			if inert && operation == "replace" && windowsLocalProviderProgram(files[selected].Declaration) {
				switch files[selected].disabledWhy {
				case programChangedReason, programMissingReason, programUnverifiedReason:
					out := legacyProgramImageRefusal(files[selected].disabledWhy)
					return refuse(out.Outcome, out.Reason)
				}
			}
			return refuse(wire.DeclarationEditOutcomeUnknown, "name")
		}
		if operation == "replace" && files[selected].Source != declarationSourceOperator {
			return refuse(wire.DeclarationEditOutcomeForbidden, "source")
		}
	}
	if operation != "remove" {
		if err := p.admitPairedName(name); err != nil {
			out := p.editFailureLocked(err)
			p.mu.Unlock()
			return out, true
		}
		for _, other := range files {
			if other.Declaration.Name != name && !other.Disabled && file.Declaration.Endpoint != "" && file.Declaration.Endpoint == other.Declaration.Endpoint {
				return refuse(wire.DeclarationEditOutcomeConflict, "endpoint")
			}
		}
	}
	var old providerFile
	if selected >= 0 {
		old = files[selected]
	}
	heldByLower := false
	lowerSource := ""
	_, declaring := ctx.Value(declarationMaskKey{}).(declarationMaskEdit)
	checkDeclarationMask := operation == "add" && declaring
	if operation == "remove" && old.Source != declarationSourceOperator {
		// The guarded disabled-name owner narrows product and installation
		// declarations, including current observations absent from the directory.
		p.mu.Unlock()
		return wire.DeclarationChange{}, false
	}
	if retirement != nil && hostRightsDeclaration(old.servingFile()) {
		if evidence.incomplete {
			return refuse(wire.DeclarationEditOutcomeUnavailable, "registration_owner")
		}
		if outcome, reason := d.checkLegacyHostRemoval(ctx, after, legacyProviderFacet(old)); outcome != wire.DeclarationEditOutcomeApplied {
			return refuse(outcome, reason)
		}
		if !retirement.reserveLocked(old.servingFile()) {
			return refuse(wire.DeclarationEditOutcomeConflict, "retiring")
		}
		p.mu.Unlock()
		if err := retirement.retire(ctx); err != nil {
			p.report(err)
			return wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeUnavailable}, true
		}
		p.mu.Lock()
		if err := providerAdmit(ctx, admit); err != nil {
			out := p.editFailureLocked(err)
			p.mu.Unlock()
			return out, true
		}
		var currentEvidence providerReadEvidence
		observed, current, _, err := p.readWithDisabledObserved(true, &currentEvidence)
		if p.closingLocked() || err != nil || currentEvidence.incomplete {
			return refuse(wire.DeclarationEditOutcomeUnavailable, "registration_owner")
		}
		revision = current
		if current != expected || !slices.ContainsFunc(observed, retirement.matches) {
			return refuse(wire.DeclarationEditOutcomeConflict, "revision")
		}
	}
	p.mu.Unlock()
	var key string
	var part registration.RegistrationSpec
	var image *applicationV3Source
	var targetImage, movedImage legacyProgramImageEdit
	verification := registration.VerificationUnverified
	reason := "identity:none"
	if operation != "remove" {
		var err error
		key, part, err = legacyRegistrationSpec(file)
		if err != nil {
			return wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeUnavailable, Reason: "unsupported:not_implemented"}, true
		}
		if windowsLocalProviderProgram(file.Declaration) {
			var why string
			targetImage, why = d.captureLegacyProgramEditImage(ctx, key, part.Program, true)
			defer targetImage.close()
			if why != "" {
				out := legacyProgramImageRefusal(why)
				out.Revision = revision
				return out, true
			}
			image = targetImage.first
			switch {
			case image == nil:
				verification, reason = registration.VerificationMissing, "identity:missing"
			case image.signed():
				verification, reason = registration.VerificationVerified, ""
			default:
				verification, reason = registration.VerificationUnverified, "identity:unverified"
			}
		} else if part.Program != "" {
			verification, reason, image = observeRegistrationImage(ctx, part.Program, nil)
			if verification == 0 {
				return wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeUnavailable, Reason: reason}, true
			}
		}
		if old.RegistrationKey != "" && old.RegistrationKey != key && windowsLocalProviderProgram(old.Declaration) {
			var why string
			movedImage, why = d.captureLegacyProgramEditImage(ctx, old.RegistrationKey, old.RegistrationKey, false)
			defer movedImage.close()
			if why != "" {
				out := legacyProgramImageRefusal(why)
				out.Revision = revision
				return out, true
			}
		}
	}
	modelHostContext := targetImage.revision != "" && samePrograms(targetImage.source.Program, ownModelHost())
	// The Registry releases this phase after its CAS, before waking providers.
	// A no-image edit has the same reservation boundary as a pinned edit.
	p.mu.Lock()
	if p.closingLocked() || ctx.Err() != nil {
		return refuse(wire.DeclarationEditOutcomeUnavailable, "registration_owner")
	}
	if p.retiring[name] != nil || !p.admitsHostRemovalOwnerLocked(name, retirement) {
		return refuse(wire.DeclarationEditOutcomeConflict, "retiring")
	}
	if !checkDeclarationMask && (targetImage.key != "" || movedImage.key != "") {
		// A declaration may be turned off or retired while native image proof
		// is being captured. Order its effective view with the directory write.
		_, current, _, err := p.readWithDisabled(true)
		if err != nil {
			return refuse(wire.DeclarationEditOutcomeUnavailable, "registration_owner")
		}
		revision = current
		if current != expected {
			return refuse(wire.DeclarationEditOutcomeConflict, "revision")
		}
	}
	domain := wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeUnavailable}
	var admissionErr error
	change := d.editProgramRegistrationWithEffects(ctx, p.mu.Unlock, programRegistrationEffects{hostRemovals: []*hostRemoval{retirement}}, func(s *applicationV3Registrations, _ map[string]applicationV3Registration) (registration.Change, error) {
		if s.revision != after {
			domain.Outcome = wire.DeclarationEditOutcomeConflict
			domain.Reason = "revision"
			return registration.Change{Outcome: registration.OutcomeConflict}, nil
		}
		if err := providerAdmit(ctx, admit); err != nil {
			admissionErr = err
			return registration.Change{}, err
		}
		oldFacet := legacyProviderFacet(old)
		oldKey, err := s.legacyFacetProgram(ctx, oldFacet)
		if err != nil {
			return registration.Change{}, err
		}
		if s.programApprovals[oldKey].Removing || s.programApprovals[key].Removing {
			domain.Outcome = wire.DeclarationEditOutcomeConflict
			domain.Reason = "removing"
			return registration.Change{Outcome: registration.OutcomeConflict}, nil
		}
		revision, err := applicationToken()
		if err != nil {
			return registration.Change{}, err
		}
		if selected >= 0 && oldKey == "" && old.Source == declarationSourceOperator {
			return registration.Change{}, errors.New("registration: legacy input has not entered authority")
		}
		for _, proof := range []legacyProgramImageEdit{targetImage, movedImage} {
			if why := proof.recheck(ctx, s); why != "" {
				domain = legacyProgramImageRefusal(why)
				return registration.Change{Outcome: registration.OutcomeConflict}, nil
			}
			if proof.key != "" {
				record, _ := s.programRecord(proof.key)
				if s.programPending(proof.key, record) {
					domain.Outcome = wire.DeclarationEditOutcomeConflict
					domain.Reason = "approval:pending"
					return registration.Change{Outcome: registration.OutcomeConflict}, nil
				}
			}
		}
		if checkDeclarationMask {
			// Compare live lower images after native capture under the final
			// owners. The declaration revision alone cannot attest a file ID
			// or a fresh product observation.
			view, err := d.programProviderProjectionLocked(ctx)
			if err != nil {
				return registration.Change{}, err
			}
			var currentEvidence providerReadEvidence
			currentFiles, current, mask, err := p.readProjectedDeclarations(ctx, true, &currentEvidence, view)
			if err != nil {
				return registration.Change{}, err
			}
			if current != expected {
				domain.Outcome, domain.Reason = wire.DeclarationEditOutcomeConflict, "revision"
				return registration.Change{Outcome: registration.OutcomeConflict}, nil
			}
			var previous providerFile
			if i := slicesIndexProvider(currentFiles, name); i >= 0 {
				previous = currentFiles[i]
				if !previous.Disabled {
					domain.Outcome, domain.Reason = wire.DeclarationEditOutcomeConflict, "name"
					return registration.Change{Outcome: registration.OutcomeConflict}, nil
				}
			}
			disabledNames = mask
			if declarationIsMasked(mask, name) {
				heldByLower, lowerSource = currentEvidence.readDeclarationMask(ctx, file.Declaration, previous)
			}
		}
		if operation == "remove" {
			record, _ := s.programRecord(oldKey)
			spec, err := s.programSpec(ctx, oldKey, s.entries)
			if err != nil {
				return registration.Change{}, err
			}
			record.Spec = spec
			record.Spec = registrationWithoutFacet(record.Spec, oldFacet)
			s.programCompatibility[oldKey] = slices.DeleteFunc(s.programCompatibility[oldKey], func(v providerFile) bool { return legacyProviderFacet(v) == oldFacet })
			if len(s.removals) >= 64 {
				return registration.Change{Outcome: registration.OutcomeUnavailable, Reason: "bound:removals"}, nil
			}
			id, err := applicationToken()
			if err != nil {
				return registration.Change{}, err
			}
			s.removals = append(s.removals, registration.RemovalReceipt{ID: id, Facet: oldFacet, Revision: revision, Accepted: registrationTime(d.now()), Cleanup: []registration.Cleanup{{Owner: "abstraction.facade", State: registration.CleanupStatePending, Reason: "unsupported:not_implemented"}, {Owner: "abstraction.rights", State: registration.CleanupStatePending, Reason: "unsupported:not_implemented"}, {Owner: "abstraction.asks", State: registration.CleanupStatePending, Reason: "unsupported:not_implemented"}}})
			record.Revision = revision
			if registrationFacetCount(record.Spec) == 0 {
				delete(s.programs, oldKey)
				delete(s.legacyPrograms, oldKey)
			} else {
				s.keepProgramShape(oldKey, record, record.Spec)
			}
		} else {
			record, exists := s.programRecord(key)
			if exists {
				spec, err := s.programSpec(ctx, key, s.entries)
				if err != nil {
					return registration.Change{}, err
				}
				record.Spec = spec
			} else {
				record = registration.Registration{Key: key, Spec: registration.RegistrationSpec{Program: part.Program, Providers: []registration.ProviderFacet{}, Servers: []registration.ServerFacet{}, Remotes: []registration.RemoteFacet{}, Applications: []registration.ApplicationFacet{}}, Source: registration.SourceOperator, State: registration.StateEnabled, IdentityEvidence: registration.IdentityEvidenceNone, Accepted: registrationTime(d.now()), Applications: []registration.ApplicationReading{}, Described: []registration.ServiceState{}}
			}
			facet := legacyProviderFacet(file)
			// The kept facet, epoch, image and condition before this edit,
			// for the runtime's allowlist reconcile (REG-CFG2).
			var kept *registration.ProviderFacet
			keptEpoch, keptSource, keptCondition := record.Epoch, s.programSources[key], registrationConditionOf(s, key, facet)
			if exists && oldKey == key {
				if v, ok := registrationFacetValue(record.Spec, facet).(registration.ProviderFacet); ok {
					c := cloneProviderFacet(v)
					kept = &c
				}
			}
			shared := targetImage.revision != "" && (oldKey != key || registrationFacetCount(record.Spec) > 1)
			allowlistOnlyEdit := file.runtimeAllowlist && operation == "replace" && kept != nil &&
				len(part.Providers) != 0 && allowlistOnly(*kept, part.Providers[0])
			if targetImage.revision != "" && len(part.Providers) != 0 {
				next := part.Providers[0]
				sameFacet := kept != nil && reflect.DeepEqual(*kept, next)
				keptApproval := s.programApprovals[key].KeptGeneration == keptEpoch
				inheritsContext := shared && keptApproval && modelHostContext && hostdeclaration.ReadsContext(next) &&
					!sameFacet && !allowlistOnlyEdit
				// Legacy callers cannot add typed config grants by editing a
				// sibling that keeps its generation or by inheriting the
				// product's special model-context grant.
				if shared && len(next.ConfigKeys) > 0 && !allowlistOnlyEdit ||
					inheritsContext ||
					machineCoreModelContext(keptSource, next) && (kept == nil || !machineCoreModelContext(keptSource, *kept)) {
					domain.Outcome = wire.DeclarationEditOutcomeConflict
					domain.Reason = "approval:pending"
					return registration.Change{Outcome: registration.OutcomeConflict}, nil
				}
			}
			if oldKey != "" && oldKey != key {
				prior, _ := s.programRecord(oldKey)
				spec, err := s.programSpec(ctx, oldKey, s.entries)
				if err != nil {
					return registration.Change{}, err
				}
				prior.Spec = registrationWithoutFacet(spec, oldFacet)
				prior.Revision = revision
				s.programCompatibility[oldKey] = slices.DeleteFunc(s.programCompatibility[oldKey], func(v providerFile) bool { return legacyProviderFacet(v) == oldFacet })
				if registrationFacetCount(prior.Spec) == 0 {
					delete(s.programs, oldKey)
					delete(s.legacyPrograms, oldKey)
				} else {
					s.keepProgramShape(oldKey, prior, prior.Spec)
				}
			}
			if selected >= 0 && oldKey == key {
				record.Spec = registrationWithoutFacet(record.Spec, oldFacet)
			}
			record.Spec = registrationReplaceFacet(record.Spec, part, facet)
			record.Revision = revision
			// A legacy edit of one facet must not retire its siblings' Keep
			// or running generations. The edited facet's binding includes
			// its own declaration bytes.
			if !shared {
				generation, err := applicationToken()
				if err != nil {
					return registration.Change{}, err
				}
				record.Epoch = generation
			}
			if targetImage.revision == "" {
				record.Verified = registrationTime(d.now())
				record.Verification = verification
				record.VerificationReason = reason
				if image != nil {
					record.IdentityEvidence = registration.IdentityEvidenceProgram
					s.keepProgramSource(key, *image)
				}
			}
			if s.programFacetSources[key] == nil {
				s.programFacetSources[key] = map[registration.FacetReference]registration.Source{}
			}
			actualSource := registration.SourceOperator
			if lowerSource != "" {
				actualSource = registrationLegacySource(lowerSource)
			}
			if actualSource == registration.SourceInstallation {
				file.DeclaredBy = declaredByInstallation
			}
			s.programFacetSources[key][facet] = actualSource
			if s.programFacetConditions[key] == nil {
				s.programFacetConditions[key] = map[registration.FacetReference]registrationFacetCondition{}
			}
			s.programFacetConditions[key][facet] = registrationFacetCondition{}
			if s.programFacetDigests[key] == nil {
				s.programFacetDigests[key] = map[registration.FacetReference]string{}
			}
			s.programFacetDigests[key][facet] = ""
			// REG-CFG2: the runtime's own allowlist reconcile of a kept
			// declaration carries the person's Keep to the new epoch when it
			// widens nothing. Every other edit leaves the Keep behind.
			sameKeptImage := targetImage.revision != "" || image != nil && *image == keptSource
			if !shared && allowlistOnlyEdit && sameKeptImage && keptSource.FileKey != "" &&
				!keptCondition.Disabled && !keptCondition.Pending && record.State == registration.StateEnabled {
				approval := s.programApprovals[key]
				if approval.KeptGeneration != "" && approval.KeptGeneration == keptEpoch && !approval.Pending && !approval.Removing {
					approval.KeptGeneration = record.Epoch
					s.programApprovals[key] = approval
				}
			}
			// The carry intent belongs to this edit alone; the stored
			// compatibility file never carries it into a later one.
			file.runtimeAllowlist = false
			file.Source = registrationSourceWord(actualSource)
			file.Generation = record.Epoch
			s.programCompatibility[key] = slices.DeleteFunc(s.programCompatibility[key], func(v providerFile) bool { return legacyProviderFacet(v) == facet })
			s.programCompatibility[key] = append(s.programCompatibility[key], file)
			if !shared {
				s.programDeclarers[key] = file.DeclaredBy
			}
			s.keepProgramShape(key, record, record.Spec)
		}
		domain.Outcome = wire.DeclarationEditOutcomeApplied
		return registration.Change{Outcome: registration.OutcomeApplied, Revision: revision}, nil
	})
	retirement.confirm()
	if change.Outcome != registration.OutcomeApplied {
		if admissionErr != nil {
			p.mu.Lock()
			domain = p.editFailureLocked(admissionErr)
			p.mu.Unlock()
			return domain, true
		}
		if domain.Outcome == wire.DeclarationEditOutcomeApplied {
			domain.Outcome = wire.DeclarationEditOutcomeUnavailable
		}
		p.mu.Lock()
		_, domain.Revision, _, _ = p.readWithDisabled(true)
		p.mu.Unlock()
		return domain, true
	}
	if operation == "replace" {
		p.recordHostReplacement(ctx, old.servingFile(), file)
	}
	if operation == "add" {
		held, err := p.finishDeclarationMask(ctx, name, disabledNames, heldByLower, admit)
		if err != nil {
			p.report(err)
			return wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeUnavailable}, true
		}
		if held {
			domain.Reason = "disabled"
		}
	}
	// This edit renews the router hosts once, including for a remote
	// binding the projection replaced.
	remotes, projected := p.projectProgramRegistrations()
	if projected != nil && !errors.Is(projected, errProviderPublicationClosed) {
		p.report(projected)
	}
	p.mu.Lock()
	_, domain.Revision, _, err = p.readWithDisabled(true)
	p.mu.Unlock()
	if err != nil {
		domain.Outcome = wire.DeclarationEditOutcomeUnavailable
	}
	p.notify("legacy provider declaration edited")
	if p.remotesChanged != nil && (domain.Reason != "disabled" || remotes) {
		if err := p.remotesChanged(); err != nil {
			p.report(err)
			domain.Reason = "hosts:unavailable"
		}
	}
	if domain.Outcome == wire.DeclarationEditOutcomeApplied && binding != nil && hostRightsDeclaration(file) {
		*binding = file.bindingID()
	}
	return domain, true
}

func (s *applicationV3Registrations) legacyFacetProgram(ctx context.Context, facet registration.FacetReference) (string, error) {
	for _, key := range s.programKeys() {
		spec, err := s.programSpec(ctx, key, s.entries)
		if err != nil {
			return "", err
		}
		if registrationHasFacet(spec, facet) {
			return key, nil
		}
	}
	return "", nil
}

func (d *applicationDirectory) checkLegacyHostRemoval(ctx context.Context, revision string, facet registration.FacetReference) (wire.DeclarationEditOutcome, string) {
	if !d.lock(ctx) {
		return wire.DeclarationEditOutcomeUnavailable, "registration_owner"
	}
	defer d.releaseDirectoryLock()
	if d.v3 == nil {
		return wire.DeclarationEditOutcomeUnavailable, "registration_owner"
	}
	outcome, reason := wire.DeclarationEditOutcomeUnavailable, ""
	err := d.withRegistrationReadLocked(ctx, func(map[string]wire.ApplicationDescriptor) error {
		s := d.v3
		if s.revision != revision {
			outcome, reason = wire.DeclarationEditOutcomeConflict, "revision"
			return nil
		}
		key, err := s.legacyFacetProgram(ctx, facet)
		if err != nil || key == "" {
			return err
		}
		if s.programApprovals[key].Removing {
			outcome, reason = wire.DeclarationEditOutcomeConflict, "removing"
			return nil
		}
		if len(s.removals) >= 64 {
			return nil
		}
		outcome = wire.DeclarationEditOutcomeApplied
		return nil
	})
	if err != nil {
		return wire.DeclarationEditOutcomeUnavailable, "registration_owner"
	}
	return outcome, reason
}
