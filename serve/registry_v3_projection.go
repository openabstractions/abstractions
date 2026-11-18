package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"

	legacy "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	inference "github.com/openabstractions/abstraction-inference/go"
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
					reason := "it is retiring"
					switch {
					case supervisor == nil:
						reason = "it has no running supervisor"
					case supervisor.file.bindingID() != binding:
						reason = "its supervisor runs another declaration"
					}
					complain(fmt.Sprintf("providers: registry read incomplete: inventory source %s: %s", name, reason))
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
		return p.registrationBindingCurrentLockedContext(ctx, host.Name, host.BindingID)
	}
	if !current() {
		return p.registrationReviewRefusal(ctx, host.Name), false
	}
	why, ok := p.nativeAdmit(ctx, host, model)
	if ok && !current() {
		return p.registrationReviewRefusal(ctx, host.Name), false
	}
	if ok {
		p.forgetLeftOut(model)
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
	return p.leftOutReason(ctx, files, model, profile)
}

// leftOutReason writes one log line for a model no host serves: the model,
// the caller and each declaration that names it with why it is left out.
// It answers program:unverified when a declaration that names the model
// waits for its program check; "" otherwise.
func (p *runtimeProviders) leftOutReason(ctx context.Context, files []providerFile, model, profile string) string {
	names := func(declared []string) bool {
		return slices.ContainsFunc(declared, func(d string) bool {
			modality, name, _ := strings.Cut(d, ":")
			return strings.EqualFold(name, model) && (profile == "" || modality == profile)
		})
	}
	var left []string
	unverified := false
	p.mu.Lock()
	supervisors := maps.Clone(p.supervisors)
	p.mu.Unlock()
	for _, f := range files {
		if !names(f.Declaration.Models) {
			continue
		}
		why := f.disabledWhy
		if f.Disabled && why == "" {
			why = "turned off"
		}
		if s := supervisors[f.Declaration.Name]; s != nil && !f.Disabled {
			state := s.state()
			why = state.Why
			if why == "" {
				why = state.Readiness.String()
			}
		} else if why == "" {
			why = "no supervisor"
		}
		unverified = unverified || why == programUnverifiedReason
		left = append(left, f.Declaration.Name+" ("+why+")")
	}
	caller := "unknown"
	if peer := inference.PeerFromContext(ctx); peer != nil {
		if path, _ := peer.Path.Get(); path != "" {
			caller = filepath.Base(path)
		}
	}
	if len(left) == 0 {
		left = []string{"none names it"}
	}
	if p.leftOutChanged(model, profile+"\x00"+caller, strings.Join(left, "; ")) {
		slog.Info("providers: no host serves a model", "model", model, "profile", profile, "caller", caller, "left_out", strings.Join(left, "; "))
	}
	if unverified {
		return programUnverifiedReason
	}
	return ""
}

// leftOutLimit bounds the remembered no-host lines; a full table starts over.
const leftOutLimit = 256

// leftOutChanged records reasons as the last no-host line of model for who
// and reports whether it differs from the line recorded before.
func (p *runtimeProviders) leftOutChanged(model, who, reasons string) bool {
	key := strings.ToLower(model) + "\x00" + who
	p.leftOutMu.Lock()
	defer p.leftOutMu.Unlock()
	if p.leftOut[key] == reasons {
		return false
	}
	if p.leftOut == nil || len(p.leftOut) >= leftOutLimit {
		p.leftOut = map[string]string{}
	}
	p.leftOut[key] = reasons
	return true
}

// forgetLeftOut drops the no-host lines of a model a host now serves.
func (p *runtimeProviders) forgetLeftOut(model string) {
	prefix := strings.ToLower(model) + "\x00"
	p.leftOutMu.Lock()
	defer p.leftOutMu.Unlock()
	for key := range p.leftOut {
		if strings.HasPrefix(key, prefix) {
			delete(p.leftOut, key)
		}
	}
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
	listCtx, listDone := context.WithTimeout(context.Background(), providerRegistrationReadBudget)
	p.relaunchForStoreLists(listCtx)
	listDone()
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
			if differ := old.followLaunchFields(next); len(differ) > 0 {
				slog.Info("providers: a provider takes its changed registration at its next start", "provider", name, "changed", strings.Join(differ, ", "))
			}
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
	p.mu.Lock()
	if p.projected != nil {
		close(p.projected)
	}
	p.projected = make(chan struct{})
	p.mu.Unlock()
	for _, retired := range pending {
		p.finishRetirement(retired.name, retired.old, retired.next)
	}
	// A kept declaration's program may have gone or come back since its
	// supervisor read it; each reconcile reads it again.
	p.recheckPrograms()
	return remotes, nil
}

// awaitProjection waits, within ctx, while a supervised provider's
// registration has a newer binding than the supervisor that serves it: the
// registry was written and its projection, which rebuilds the router hosts,
// has not ended yet, or an installation pass that a replaced package program
// asked for (requestPackagePass) has not ended yet. It also waits while a
// supervised provider's router host is on its way: its program's first check
// is due, or the router does not carry its host with its binding yet
// (routerHostBehind). It reports whether it waited, so a route read before
// is read again.
func (p *runtimeProviders) awaitProjection(ctx context.Context) (bool, error) {
	waited, checked := false, false
	for {
		// A registry read that met an edit under way withdraws the host view
		// until a stable read publishes it again; the call waits for it.
		if b := p.hostBindings; b != nil {
			if current := b.current.Load(); current != nil && (current.view == nil || current.adopting || current.pending != 0) {
				waited = true
				if err := b.awaitSettled(ctx); err != nil {
					slog.Info("providers: a call waited for the host view and goes on without it", "error", err)
					return waited, err
				}
			}
		}
		p.mu.Lock()
		pending := p.packagePassDue > p.packagePassDone
		if bindings, scoped := p.registrationBindingsLockedContext(ctx); scoped && !p.closingLocked() {
			for name, binding := range bindings {
				if s := p.supervisors[name]; s != nil && s.file.bindingID() != binding {
					pending = true
					break
				}
			}
		}
		if p.projected == nil {
			p.projected = make(chan struct{})
		}
		projected := p.projected
		p.mu.Unlock()
		if pending {
			waited = true
			select {
			case <-projected:
			case <-ctx.Done():
				return waited, ctx.Err()
			}
			continue
		}
		// A projected supervisor holds its host back until its program is
		// checked. The check runs here once, as a route read would run it,
		// and its change renews the router hosts.
		if !checked && p.imageCheckDue() {
			checked, waited = true, true
			p.recheckProgramsContext(ctx)
			continue
		}
		var routes *router.Router
		if p.hostBindings != nil {
			routes = p.hostBindings.router
		}
		if routes == nil {
			return waited, nil
		}
		renewed := routes.Renewed()
		name := p.routerHostBehind(routes)
		if name == "" {
			return waited, nil
		}
		waited = true
		select {
		case <-renewed:
		case <-projected:
		case <-ctx.Done():
			slog.Info("providers: a call waited for a provider's router host and goes on without it", "provider", name, "error", ctx.Err())
			return waited, ctx.Err()
		}
	}
}

// imageCheckDue reports whether a supervised provider that mediates
// inference waits only for its program's first check: it holds no child,
// reads program:unverified, and its saved image was never read.
func (p *runtimeProviders) imageCheckDue() bool {
	for _, s := range p.servingNow() {
		if !s.imageChecked.Load() && s.mediatesInference() && s.imageBlockReason() == programUnverifiedReason {
			return true
		}
	}
	return false
}

// servingNow is the supervisors that serve now, retiring ones left out, read
// without the registry: the projection wait before it holds a call while a
// registration is newer than its supervisor.
func (p *runtimeProviders) servingNow() []*providerSupervisor {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]*providerSupervisor, 0, len(p.supervisors))
	for name, s := range p.supervisors {
		if p.retiring[name] == nil {
			out = append(out, s)
		}
	}
	return out
}

// routerHostBehind names a supervised provider whose router host is on its
// way: the native host build makes a host for it (routedHost) and routes
// does not carry that host with the supervisor's binding yet. It answers ""
// when routes carries every one.
func (p *runtimeProviders) routerHostBehind(routes *router.Router) string {
	carried := map[string]string{}
	for _, h := range routes.Hosts() {
		carried[h.Name] = h.BindingID
	}
	for _, s := range p.servingNow() {
		switch s.routedHost() {
		case routedNone:
			continue
		case routedMissing:
			if len(s.file.Declaration.Models) == 0 || s.endpoint == "" {
				continue
			}
		case routedServing:
			if s.endpointErr != nil {
				continue
			}
		}
		if name := s.file.Declaration.Name; carried[name] != s.file.bindingID() {
			return name
		}
	}
	return ""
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

// facetServesModality reports whether facet serves modality's contract.
// Profile chat is served by chat@1 or by chat@3 alone.
func facetServesModality(facet registration.ProviderFacet, modality string) bool {
	contract := profileContracts[modality]
	return contract != "" && (slices.Contains(facet.Services, contract) ||
		modality == router.ProfileChat && slices.Contains(facet.Services, inference.ChatV3Contract))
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
		if models[model] || !facetServesModality(facet, model.Modality) {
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
		if extensions[extension] || !facetServesModality(facet, extension.Modality) {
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

// withFacetWords is the recorded declaration d with every field the
// registration's facet carries taken from facet, as
// providerFacetCompatibility projects it: program, line, endpoint,
// services, guarantees, resources, models, extensions and activation. The
// transport, role, host and remote trust stay as d records them, and a
// declaration that serves a profile without naming it stays without it
// while that is the only one it serves. A facet names a profile through its
// models alone, so a provider that lists its models live, or that named a
// profile it still serves and no model of it, keeps its recorded profiles.
func withFacetWords(d, facet providerDeclaration) providerDeclaration {
	implied := map[string]bool{}
	profiles := d.mediatedInferenceProfiles()
	_, recordedModels := router.DeclaredModels(d.Models, profiles)
	for _, profile := range profiles {
		if resource := "profile:" + profile; !slices.Contains(d.Resources, resource) {
			implied[resource] = true
		}
	}
	d.Program = facet.Program
	d.Arguments = sameOr(d.Arguments, facet.Arguments)
	d.Endpoint = facet.Endpoint
	d.Contracts = sameOr(d.Contracts, facet.Contracts)
	d.Guarantees = sameOr(d.Guarantees, facet.Guarantees)
	recorded := d.Resources
	served := d.mediatedInferenceProfiles()
	d.Resources = slices.Clone(facet.Resources)
	if !slices.ContainsFunc(d.Resources, func(resource string) bool { return strings.HasPrefix(resource, "profile:") && !implied[resource] }) {
		d.Resources = slices.DeleteFunc(d.Resources, func(resource string) bool { return implied[resource] })
	}
	for _, resource := range recorded {
		profile, named := strings.CutPrefix(resource, "profile:")
		if named && !slices.Contains(d.Resources, resource) && (d.liveModels() || slices.Contains(served, profile) && len(recordedModels[profile]) == 0) {
			d.Resources = append(d.Resources, resource)
		}
	}
	if len(d.Resources) == len(recorded) && !slices.ContainsFunc(d.Resources, func(resource string) bool { return !slices.Contains(recorded, resource) }) {
		d.Resources = recorded
	}
	d.Models = sameOr(d.Models, facet.Models)
	d.SupportedExtensions = sameOr(d.SupportedExtensions, facet.SupportedExtensions)
	d.Activation = facet.Activation
	return d
}

// sameOr is recorded while it holds the words of current, else a copy of
// current: a list without words keeps its recorded spelling.
func sameOr[S ~[]E, E comparable](recorded, current S) S {
	if slices.Equal(recorded, current) {
		return recorded
	}
	return slices.Clone(current)
}
