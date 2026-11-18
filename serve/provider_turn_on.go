package main

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-identity/fileid"
	inference "github.com/openabstractions/abstraction-inference/go"
)

type declarationPersonKey struct{}

type declarationMaskEdit struct{ person func() error }
type declarationMaskKey struct{}

func (r *registryReceiver) declarationContext(name string) (context.Context, inference.Subject, func()) {
	ctx, caller := r.peerContext(), r.caller()
	providers := r.host.registry.providers
	if providers == nil {
		return ctx, caller, func() {}
	}
	mask, _, err := providers.disabledDeclarations()
	if err != nil || !mask[name] {
		return ctx, caller, func() {}
	}
	person, release, err := r.personProviderAdmission(caller)
	if err == nil {
		ctx = context.WithValue(ctx, declarationPersonKey{}, person)
	}
	return ctx, caller, release
}

// Published Declare keeps an existing mask unless this exact native call
// also proves the person. The separate AddHost and migration owners retain
// their existing edit behavior.
func (p *runtimeProviders) finishDeclarationMask(ctx context.Context, name string, observed []byte, held bool, admit func() error) (bool, error) {
	edit, isDeclare := ctx.Value(declarationMaskKey{}).(declarationMaskEdit)
	if !isDeclare {
		return false, p.setDisabledObserved(ctx, name, false, observed, admit)
	}
	var names []string
	if len(observed) > 0 {
		if err := json.Unmarshal(observed, &names); err != nil {
			return false, err
		}
	}
	if !slices.Contains(names, name) {
		return false, nil
	}
	if edit.person == nil || edit.person() != nil {
		return held, nil
	}
	check := func() error {
		if err := providerAdmit(ctx, admit); err != nil {
			return err
		}
		return edit.person()
	}
	return false, p.setDisabledObserved(ctx, name, false, observed, check)
}

func declarationIsMasked(observed []byte, name string) bool {
	var names []string
	return len(observed) > 0 && json.Unmarshal(observed, &names) == nil && slices.Contains(names, name)
}

func (e *providerReadEvidence) offListHoldsProvider(ctx context.Context, file providerFile, masked bool) bool {
	if masked && file.Source == declarationSourceOperator && (file.RegistrationKey == "" || file.explicitOperator) {
		held, _ := e.readDeclarationMask(ctx, file.Declaration, providerFile{})
		return held
	}
	return masked
}

// readDeclarationMask permits an independent native declaration only when a
// complete source reading and local file identities distinguish its image.
// The source is reported separately when it actually matches.
func (e *providerReadEvidence) readDeclarationMask(ctx context.Context, current providerDeclaration, previous providerFile) (held bool, source string) {
	if e == nil || e.incomplete || e.lowerIncomplete {
		return true, ""
	}
	lower := e.lowerDeclarations
	if previous.Source == declarationSourceInstallation || previous.Source == declarationSourceProduct {
		lower = append(slices.Clone(lower), previous)
	}
	if current.Program == "" {
		for _, file := range lower {
			declared := file.Declaration
			if current.Name != declared.Name || current.role() != declared.role() {
				continue
			}
			if current.Host != nil && declared.Host != nil && current.Host.Base == declared.Host.Base && current.Host.Kind == declared.Host.Kind ||
				current.Endpoint != "" && current.Endpoint == declared.Endpoint {
				return true, file.Source
			}
		}
		return true, ""
	}
	image, err := openPanelImage(ctx, fileid.Self, current.Program, fileid.RefuseLinks)
	if err != nil {
		return true, ""
	}
	defer image.Close()
	for _, file := range lower {
		if file.Declaration.Name != current.Name || file.pendingInstallation {
			continue
		}
		program := file.Declaration.Program
		if program == "" && file.Source == declarationSourceProduct {
			program = file.ProductProgram
		}
		if program == "" {
			return true, ""
		}
		oldID, err := panelImage(ctx, fileid.Self, program, fileid.RefuseLinks)
		if err != nil {
			return true, ""
		}
		if image.FileID().Equal(oldID) {
			return true, file.Source
		}
	}
	return false, ""
}

// personProviderAdmission retains the same native Panel proof as the message
// operator. Provider edits also require the existing provider.manage decision.
func (r *registryReceiver) personProviderAdmission(caller inference.Subject) (func() error, func(), error) {
	check, release, outcome := r.host.registry.programDirectory().retainPersonOperator(r.ctx, r.call)
	if release == nil {
		release = func() {}
	}
	admit := r.host.registry.operator.providerEditAdmission(r.ctx, caller, ActionProviderManage)
	verify := func(outcome msg.Outcome) error {
		switch outcome {
		case msg.OutcomePage:
			return admit()
		case msg.OutcomeUnavailable:
			return providerAdmissionError("unavailable")
		default:
			return providerAdmissionError("forbidden")
		}
	}
	if outcome != msg.OutcomePage {
		return nil, release, verify(outcome)
	}
	guard := func() error {
		if r.caller() != caller || caller.Program == "" {
			return providerAdmissionError("forbidden")
		}
		return verify(check())
	}
	if err := guard(); err != nil {
		return nil, release, err
	}
	return guard, release, nil
}

func (r *registryReceiver) TurnOnDeclaration(name, revision string) (wire.DeclarationChange, error) {
	if r.call == nil {
		return wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeForbidden}, nil
	}
	admit, release, err := r.personProviderAdmission(r.caller())
	defer release()
	if err != nil {
		var refusal providerAdmissionError
		if errors.As(err, &refusal) {
			return wire.DeclarationChange{Outcome: declarationEditRefusal(string(refusal))}, nil
		}
		return wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeUnavailable}, nil
	}
	if !providerName.MatchString(name) || revision == "" {
		return wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeInvalid, Reason: "name_or_revision"}, nil
	}
	return r.host.registry.providers.turnOnOffList(r.ctx, name, revision, admit), nil
}

func (p *runtimeProviders) turnOnOffList(ctx context.Context, name, expected string, admit func() error) wire.DeclarationChange {
	ctx, finish := p.beginHostAuthorityEdit(ctx, name)
	if finish == nil {
		return wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeUnavailable}
	}
	defer finish()
	p.productDeclarationsContext(ctx)
	p.mu.Lock()
	var changed bool
	result := p.turnOnOffListLocked(ctx, name, expected, admit, &changed)
	p.mu.Unlock()
	if changed {
		p.refreshProgramRegistrations(ctx)
		p.requestProgramReview()
		p.notify("provider turned on")
		p.requestInstallationDiscovery()
	}
	return result
}

// Hold the provider and registration owners in their usual order. The
// off-list-only operation must not race a registration of the same name.
func (p *runtimeProviders) turnOnOffListLocked(ctx context.Context, name, expected string, admit func() error, changed *bool) wire.DeclarationChange {
	if err := providerAdmit(ctx, admit); err != nil {
		return p.editFailureLocked(err)
	}
	unavailable := wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeUnavailable, Reason: "registration_owner"}
	if p.closingLocked() {
		return unavailable
	}
	result := unavailable
	apply := func(view providerRegistryProjection) error {
		var evidence providerReadEvidence
		files, revision, mask, err := p.readProjectedDeclarations(ctx, true, &evidence, view)
		if err != nil || evidence.incomplete {
			return err
		}
		if revision != expected {
			result = wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeConflict, Revision: revision, Reason: "revision"}
			return nil
		}
		if p.retiring[name] != nil || p.hostRemovalPendingLocked(name) {
			result = wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeConflict, Revision: revision, Reason: "retiring"}
			return nil
		}
		var names []string
		if len(mask) > 0 {
			if err := json.Unmarshal(mask, &names); err != nil {
				return err
			}
		}
		if slices.Contains(names, name) {
			if view.holds.imports || view.holds.names[name] {
				result = wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeConflict, Revision: revision, Reason: "set_aside"}
				return nil
			}
			if slices.ContainsFunc(view.canonical, func(f providerFile) bool { return f.Declaration.Name == name }) {
				result = wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeConflict, Revision: revision, Reason: "registration"}
				return nil
			}
			// A discovered installation engine has only a presence row until
			// its own registration and Keep. Other raw sources stay held.
			if i := slicesIndexProvider(files, name); i >= 0 && !files[i].pendingInstallation {
				result = wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeUnavailable, Reason: "registration_review"}
				return nil
			}
			readRevision := func() (string, error) {
				files, revision, _, err := p.readProjectedDeclarations(ctx, true, nil, view)
				if i := slicesIndexProvider(files, name); err == nil && i >= 0 && !files[i].pendingInstallation {
					return "", providerConflictError("registration_review")
				}
				return revision, err
			}
			check := p.commitAdmissionWithRevision(ctx, expected, name, false, admit, readRevision)
			if err := p.setDisabledObserved(ctx, name, false, mask, check); err != nil {
				return err
			}
			*changed = true
			_, revision, _, err = p.readProjectedDeclarations(ctx, false, nil, view)
			if err != nil {
				return err
			}
		} else if err := providerAdmit(ctx, admit); err != nil {
			return err
		}
		result = wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeApplied, Revision: revision}
		return nil
	}
	var directory *applicationDirectory
	if p.registrationDirectory != nil {
		directory = p.registrationDirectory()
	}
	var err error
	if directory == nil {
		err = apply(providerRegistryProjection{})
	} else if !directory.lock(ctx) {
		return unavailable
	} else {
		err = directory.withRegistrationReadLocked(ctx, func(map[string]wire.ApplicationDescriptor) error {
			view, err := directory.programProviderProjectionLocked(ctx)
			if err != nil {
				return err
			}
			return apply(view)
		})
		directory.releaseDirectoryLock()
	}
	if err != nil {
		p.report(err)
		return p.editFailureLocked(err)
	}
	return result
}

// The registration owner clears the observed mask under its storage lock.
// If the index write later fails, a disabled record still holds every facet.
func (p *runtimeProviders) registrationTurnOn(ctx context.Context, spec registration.RegistrationSpec, admit func() error) (programRegistrationTurnOn, error) {
	if p == nil {
		return programRegistrationTurnOn{}, providerAdmissionError("unavailable")
	}
	disabled, mask, err := p.disabledDeclarations()
	if err != nil {
		return programRegistrationTurnOn{}, err
	}
	var edit programRegistrationTurnOn
	var names []string
	for _, facet := range registrationReferences(spec) {
		if facet.Kind != registration.FacetKindApplication && disabled[facet.Name] {
			names = append(names, facet.Name)
			edit.masked = append(edit.masked, facet)
		}
	}
	if len(names) > 0 {
		edit.clearMask = func() error { return p.setDisabledNamesObserved(ctx, names, false, mask, admit) }
	}
	return edit, nil
}

// Retain the old effective holds of a mixed enabled record in the index
// before clearing its mask. Either write can fail while these facets stay off.
func (turnOn *programRegistrationTurnOn) holdMaskedFacets(ctx context.Context, s *applicationV3Registrations, key string, row registration.Registration) error {
	if !slices.ContainsFunc(turnOn.masked, func(ref registration.FacetReference) bool {
		return !registrationConditionOf(s, key, ref).Disabled
	}) {
		return nil
	}
	revision, err := applicationToken()
	if err != nil {
		return err
	}
	row.Revision = revision
	conditions := maps.Clone(s.programFacetConditions[key])
	if conditions == nil {
		conditions = map[registration.FacetReference]registrationFacetCondition{}
	}
	for _, ref := range turnOn.masked {
		condition := registrationConditionOf(s, key, ref)
		condition.Disabled = true
		conditions[ref] = condition
	}
	s.programs = maps.Clone(s.programs)
	s.programs[key] = row
	s.programFacetConditions[key] = conditions
	turnOn.staged, err = s.persistWithIndexReceiptLocked(ctx, s.entries)
	return err
}
