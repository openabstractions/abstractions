package main

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	legacy "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-router/go"
)

// Rename allowance, P4, 2026-11-04: schema maxima are64 application
// manifests, each16 model needs +16 choosers +1 host spelling, plus2 servers.
const maxRegistrationSpecBytes = 262144 + 64*(16+16+1) + 2

// providerFacetCompatibility is the boundary to the published declaration and
// router@1 representation. Canonical specs retain literal typed model names.
func providerFacetCompatibility(program string, facet registration.ProviderFacet) providerFile {
	d := providerDeclaration{Name: facet.Name, Program: program, Arguments: slices.Clone(facet.Arguments), Endpoint: facet.Endpoint, Transport: transportNative, Contracts: slices.Clone(facet.Services), Guarantees: slices.Clone(facet.Guarantees), Resources: slices.Clone(facet.Resources), Models: []string{}, Activation: facet.Activation.String()}
	for _, model := range facet.Models {
		resource := "profile:" + model.Modality
		if !slices.Contains(d.Resources, resource) {
			d.Resources = append(d.Resources, resource)
		}
		d.Models = append(d.Models, model.Modality+":"+model.Model)
	}
	for _, extension := range facet.RequiredExtensions {
		d.SupportedExtensions = append(d.SupportedExtensions, providerExtension{Profile: extension.Modality, Key: extension.Key})
	}
	// Clone through the generated codec: the routing holder cannot retain an
	// alias into the caller's or canonical store's slices.
	copy := facet
	if raw, err := registrationEncoded(registration.EncodeProviderFacet, &facet); err == nil {
		if v, err := registration.DecodeProviderFacet(raw); err == nil {
			copy = *v
		}
	}
	return providerFile{Version: providerFileVersion, Declaration: d, ProviderFacet: &copy}
}

func registrationProviderFiles(record registration.Registration) []providerFile {
	out := []providerFile{}
	for _, facet := range record.Spec.Providers {
		out = append(out, providerFacetCompatibility(record.Spec.Program, facet))
	}
	for _, facet := range record.Spec.Servers {
		out = append(out, providerFile{Version: providerFileVersion, Declaration: serverFacetCompatibility(facet)})
	}
	for i := range out {
		out[i].Generation = record.Epoch
		out[i].RegistrationKey = record.Key
		out[i].registrationSource = record.Source
		out[i].Source = record.Source.String()
		if record.Source == registration.SourceSelfRegistration {
			out[i].Source = declarationSourceOperator
		}
		if record.Source == registration.SourceProductRecord {
			out[i].Source = declarationSourceProduct
		}
		if stamp, err := time.Parse(time.RFC3339Nano, record.Accepted); err == nil {
			out[i].DeclaredAt = stamp.UnixMilli()
		}
		out[i].Disabled = record.State != registration.StateEnabled || record.Verification == registration.VerificationMissing || record.Verification == registration.VerificationChanged
		out[i].disabledWhy = registrationDisabledWhy(record, record.State == registration.StatePendingApproval)
	}
	return out
}

// registrationDisabledWhy names why a registration reads disabled when the
// runtime, not the person, disabled it (facade FAC-R7); "" otherwise.
const (
	registrationDisabledReason  = "registration:disabled"
	registrationPreparingReason = "registration:preparing"
)

func registrationDisabledWhy(record registration.Registration, pending bool) string {
	switch {
	case record.State == registration.StateDisabled:
		return registrationDisabledReason
	case record.Verification == registration.VerificationMissing:
		return "program:missing"
	case record.Verification == registration.VerificationChanged:
		return programChangedReason
	case pending || record.State == registration.StatePendingApproval:
		return "approval:pending"
	}
	return ""
}

// disabledReason is the why a disabled declaration lists. A changed image can
// hold an enabled installation provider for review. An explicit Off wins.
func (f providerFile) disabledReason() string {
	if f.listProgramChanged {
		return programChangedReason
	}
	if f.disabledWhy == registrationDisabledReason || f.disabledWhy == registrationPreparingReason ||
		f.disabledWhy == approvalPendingReason || f.disabledWhy == programUnverifiedReason || f.Source == declarationSourceOperator && f.disabledWhy != "" {
		return f.disabledWhy
	}
	return "operator"
}

func registrationSourceWord(source registration.Source) string {
	switch source {
	case registration.SourceInstallation:
		return declarationSourceInstallation
	case registration.SourceProductRecord:
		return declarationSourceProduct
	default:
		return declarationSourceOperator
	}
}

func (p *runtimeProviders) registrationBindingCurrentLocked(name, binding string) bool {
	return p.registrationBindingCurrentLockedContext(context.Background(), name, binding)
}

func (p *runtimeProviders) registrationBindingCurrentLockedContext(ctx context.Context, name, binding string) bool {
	bindings, scoped := p.registrationBindingsLockedContext(ctx)
	return !scoped || bindings[name] == binding
}

func (p *runtimeProviders) registrationBindingsLocked() (map[string]string, bool) {
	return p.registrationBindingsLockedContext(context.Background())
}

func (p *runtimeProviders) registrationBindingsLockedContext(ctx context.Context) (map[string]string, bool) {
	return p.registrationBindingsObservedLocked(ctx, nil)
}

func (p *runtimeProviders) registrationBindingsObservedLocked(ctx context.Context, evidence *providerReadEvidence) (map[string]string, bool) {
	if ctx.Err() != nil {
		return nil, true
	}
	if p.registrationDirectory == nil {
		return nil, false
	}
	directory := p.registrationDirectory()
	if directory == nil {
		return nil, false
	}
	if evidence != nil {
		evidence.inventoryRegistry = directory.inventoryRegistryGeneration()
	}
	bindings := map[string]string{}
	files, _, err := p.readCachedObservedContext(ctx, evidence)
	if err != nil {
		return bindings, true
	}
	for _, file := range servingView(files) {
		if !file.Disabled {
			name, binding := file.Declaration.Name, file.bindingID()
			bindings[name] = binding
			if evidence != nil && slices.Contains(file.Declaration.Contracts, storageInventorySource) {
				supervisor := p.supervisors[name]
				if supervisor == nil || supervisor.file.bindingID() != binding || p.retiring[name] != nil {
					evidence.markIncomplete()
				}
			}
		}
	}
	return bindings, true
}

func (p *runtimeProviders) registrationAdmit(ctx context.Context, host *router.Host, model string) (string, bool) {
	if p == nil || host == nil {
		return "", true
	}
	current := func() bool {
		if p.registrationDirectory == nil || p.registrationDirectory() == nil || host.BindingID == "" || strings.HasPrefix(host.BindingID, "paired:") {
			return true
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.registrationBindingCurrentLocked(host.Name, host.BindingID)
	}
	if !current() {
		return p.registrationReviewRefusal(ctx, host.Name), false
	}
	why, ok := p.nativeAdmit(ctx, host, model)
	if ok && !current() {
		return p.registrationReviewRefusal(ctx, host.Name), false
	}
	return why, ok
}

// approvalPendingReason is why a model waits: a provider declaration that
// names it waits for the person's Keep in the OpenAbstractions question.
const approvalPendingReason = "approval:pending"

// waitingReason answers the inference provider's Waiting: approval:pending
// for a model for profile that only a declaration waiting for the person's
// Keep names, the added part of a served one included; "" otherwise.
func (p *runtimeProviders) waitingReason(ctx context.Context, model, profile string) string {
	if p == nil || model == "" {
		return ""
	}
	if p.returnedImageReview.Load() != nil {
		p.recheckProgramsContext(ctx)
	}
	files, _, err := p.readCached()
	if err != nil {
		return ""
	}
	for _, f := range files {
		var waiting []string
		why := approvalPendingReason
		switch {
		case f.serving != nil:
			waiting = f.serving.waiting
		case f.Disabled && f.disabledWhy == approvalPendingReason:
			waiting = f.Declaration.Models
		case f.Disabled && f.disabledWhy == programChangedReason:
			waiting, why = f.Declaration.Models, programChangedReason
		}
		for _, declared := range waiting {
			modality, name, _ := strings.Cut(declared, ":")
			if strings.EqualFold(name, model) && (profile == "" || modality == profile) {
				// This need raises the question the person answers again when
				// the one asked expired: the Keep of a waiting change, or the
				// program review of a changed program image.
				if why == programChangedReason {
					if p.programReviewNeed != nil {
						p.programReviewNeed(f.RegistrationKey)
					}
				} else if p.registrationDirectory != nil {
					p.registrationDirectory().reaskKeep(f.RegistrationKey)
				}
				return why
			}
		}
	}
	return ""
}

// programChangedReason is why a model waits whose provider program image
// changed and waits for the person's review in the OpenAbstractions question.
const programChangedReason = "program:changed"

func (p *runtimeProviders) registrationReviewRefusal(ctx context.Context, name string) string {
	files, _, _, err := p.readWithDisabledObservedContext(ctx, true, nil, false)
	if i := slicesIndexProvider(files, name); err == nil && i >= 0 && files[i].Disabled {
		if files[i].disabledWhy == registrationDisabledReason {
			return registrationDisabledReason
		}
		if files[i].offListHeld {
			return "registration:off-list"
		}
	}
	if p.programReviewProviderQuestion != nil {
		if question := p.programReviewProviderQuestion(name); question != "" {
			return "registration:changed; review open OpenAbstractions question " + question
		}
	}
	return "registration:changed"
}

var errProviderPublicationClosed = errors.New("providers: publication owner closed")

func (p *runtimeProviders) refreshProgramRegistrations(ctx context.Context) {
	if err := p.refreshProgramRegistrationsChecked(); err != nil && !errors.Is(err, errProviderPublicationClosed) {
		p.report(err)
	}
}

func (p *runtimeProviders) refreshProgramRegistrationsChecked() error {
	remotes, err := p.projectProgramRegistrations()
	if err != nil {
		return err
	}
	p.mu.Lock()
	refreshRemotes := p.remotesChanged
	p.mu.Unlock()
	if remotes && refreshRemotes != nil {
		if err := refreshRemotes(); err != nil {
			p.report(err)
		}
	}
	return nil
}

// projectProgramRegistrations reconciles the supervisors with the current
// declarations. It reports whether a remote binding changed, which the
// caller answers by renewing the router hosts once.
func (p *runtimeProviders) projectProgramRegistrations() (bool, error) {
	// Publication removes eligibility immediately through the directory read.
	// FAC-R8 ends the supervised child at retirement. Accepted operation
	// records remain reachable through the runtime's mediation owner.
	type retirement struct {
		name      string
		old, next *providerSupervisor
	}
	pending := []retirement{}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return false, errProviderPublicationClosed
	}
	files, _, err := p.readCached()
	if err != nil {
		p.mu.Unlock()
		return false, err
	}
	selected := map[string]providerFile{}
	for _, f := range servingView(files) {
		if !f.Disabled && f.Declaration.role() != legacy.DeclarationRoleHost {
			selected[f.Declaration.Name] = f
		}
	}
	// A remote's router host admits only its supervisor's current binding.
	// Any remote binding this projection replaces renews the router hosts.
	remotes := false
	// Retiring a binding can put its successor back under the same name.
	// Visit only the names present at the start of this projection.
	for _, name := range slices.Sorted(maps.Keys(p.supervisors)) {
		old := p.supervisors[name]
		next, ok := selected[name]
		if ok && old.file.bindingID() == next.bindingID() {
			delete(selected, name)
			continue
		}
		remotes = remotes || old.file.Declaration.remote() || ok && next.Declaration.remote()
		retired := p.beginRetirementLocked(name)
		if ok {
			p.supervisors[name] = newProviderSupervisor(p, next)
		}
		delete(selected, name)
		if retired != nil {
			pending = append(pending, retirement{name: name, old: retired})
		}
	}
	for name, f := range selected {
		next := newProviderSupervisor(p, f)
		p.supervisors[name] = next
		remotes = remotes || f.Declaration.remote()
		if p.retiring[name] == nil {
			pending = append(pending, retirement{name: name, next: next})
		}
	}
	p.mu.Unlock()
	p.notify("provider registry projected")
	for _, retired := range pending {
		p.finishRetirement(retired.name, retired.old, retired.next)
	}
	// A kept declaration's program may have gone or come back since its
	// supervisor read it; each reconcile reads it again.
	p.recheckPrograms()
	return remotes, nil
}

// decodeProviderRegistration receives the generated spec channel used by
// installed declarations and producers. Observed authority fields never enter
// through this channel; the registration receiver owns their publication.
func decodeProviderRegistration(raw []byte) (registration.RegistrationSpec, error) {
	if len(raw) > maxRegistrationSpecBytes {
		return registration.RegistrationSpec{}, errors.New("registration: spec bytes")
	}
	spec, err := registration.DecodeRegistrationSpec(raw)
	if err != nil {
		return registration.RegistrationSpec{}, err
	}
	if reason := registrationSpecValid(*spec); reason != "" {
		return registration.RegistrationSpec{}, errors.New("registration: " + reason)
	}
	return *spec, nil
}

func validProviderFacet(program string, facet registration.ProviderFacet) string {
	projection := providerFacetCompatibility(program, facet).Declaration
	// The legacy packed spelling can exceed the old input's model-string cap.
	// The new generated codec owns each typed member's independent bound.
	projection.Models = nil
	projection.Guarantees = nil
	projection.Resources = slices.Clone(facet.Resources)
	projection.SupportedExtensions = nil
	if reason := validProviderDeclaration(projection); reason != "" {
		return reason
	}
	models := map[registration.ScopedModel]bool{}
	for _, model := range facet.Models {
		if models[model] || profileContracts[model.Modality] == "" || !slices.Contains(facet.Services, profileContracts[model.Modality]) {
			return "models"
		}
		models[model] = true
	}
	guarantees := map[string]bool{}
	for _, guarantee := range facet.Guarantees {
		if guarantees[guarantee] {
			return "guarantees"
		}
		guarantees[guarantee] = true
	}
	extensions := map[registration.RequiredExtension]bool{}
	for _, extension := range facet.RequiredExtensions {
		if extensions[extension] || profileContracts[extension.Modality] == "" || !slices.Contains(facet.Services, profileContracts[extension.Modality]) {
			return "required_extensions"
		}
		extensions[extension] = true
	}
	for _, resource := range facet.Resources {
		if strings.HasPrefix(resource, "profile:") {
			return "resources"
		}
	}
	return ""
}
