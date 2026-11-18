package main

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"maps"
	"os"
	"runtime"
	"slices"
	"strings"
	"time"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	router "github.com/openabstractions/abstraction-router/go"
)

func legacyRegistrationSpec(file providerFile) (string, registration.RegistrationSpec, error) {
	d := file.Declaration
	spec := registration.RegistrationSpec{Providers: []registration.ProviderFacet{}, Servers: []registration.ServerFacet{}, Remotes: []registration.RemoteFacet{}, Applications: []registration.ApplicationFacet{}}
	profiles := d.mediatedInferenceProfiles()
	switch {
	case d.host():
		f := registration.ServerFacet{Name: d.Name, Base: d.Host.Base, Kind: d.Host.Kind, Hosted: d.Host.Hosted, Credential: d.Host.Credential, Modalities: slices.Clone(d.resources("profile"))}
		f.Ceiling = d.Host.wire().Ceiling
		spec.Servers = append(spec.Servers, f)
		return d.Name, spec, nil
	case d.remote():
		if d.Remote == nil || d.Remote.ServerKeySHA256 == "" || len(profiles) == 0 {
			return "", spec, errors.New("legacy remote proof/configuration unavailable")
		}
		spec.Remotes = append(spec.Remotes, registration.RemoteFacet{Name: d.Name, Endpoint: d.Endpoint, ServerName: d.Remote.ServerName, ServerKeySHA256: d.Remote.ServerKeySHA256, Credential: d.Remote.Credential, Modalities: profiles})
		return "remote:" + d.Remote.ServerKeySHA256, spec, nil
	default:
		spec.Program = identity.NormalizeSubjectProgram(d.Program)
		var facet registration.ProviderFacet
		if file.ProviderFacet != nil {
			facet = *file.ProviderFacet
		} else {
			activation, ok := registration.ParseActivation(d.Activation)
			if !ok {
				return "", spec, errors.New("legacy activation")
			}
			facet = registration.ProviderFacet{Name: d.Name, Arguments: slices.Clone(d.Arguments), Endpoint: d.Endpoint, Services: slices.Clone(d.Contracts), Guarantees: nonNil(slices.Clone(d.Guarantees)), Activation: activation, Resources: []string{}, Models: []registration.ScopedModel{}, RequiredExtensions: []registration.RequiredExtension{}, Engines: []registration.EngineFact{}, Recipes: []registration.ModelRecipe{}}
			for _, resource := range d.Resources {
				if !strings.HasPrefix(resource, "profile:") {
					facet.Resources = append(facet.Resources, resource)
				}
			}
			_, models := router.DeclaredModels(d.Models, profiles)
			for _, profile := range profiles {
				for _, model := range models[profile] {
					facet.Models = append(facet.Models, registration.ScopedModel{Modality: profile, Model: model})
				}
			}
			for _, extension := range d.SupportedExtensions {
				facet.RequiredExtensions = append(facet.RequiredExtensions, registration.RequiredExtension{Modality: extension.Profile, Key: extension.Key})
			}
		}
		spec.Providers = append(spec.Providers, facet)
		return spec.Program, spec, nil
	}
}

func registrationLegacySource(source string) registration.Source {
	switch source {
	case declarationSourceInstallation:
		return registration.SourceInstallation
	case declarationSourceProduct:
		return registration.SourceProductRecord
	default:
		return registration.SourceOperator
	}
}

// pinFirstUnsignedRegistrationImage pins the bytes of a Windows unsigned
// program's first image at its locator, as registry@3 does for a program it
// receives (registry_v3.go). Every launch and review check refuses an
// unsigned source without its digest (holdSavedProviderImage), so an
// installation declaration registered without one, such as an engine MSI's
// program that skips the Keep, would read program:changed at once. The
// returned hold excludes writes and deletes until the caller closes it after
// the registration CAS; the pinned FileKey, signature reading and digest all
// describe that held image. It returns a nil hold when no pin applies.
func pinFirstUnsignedRegistrationImage(ctx context.Context, image applicationV3Source) (*oasetup.HeldApplicationManifest, applicationV3Source, error) {
	if runtime.GOOS != "windows" || image.Proof != identity.ProofUnsigned || image.ImageSHA256 != "" {
		return nil, image, nil
	}
	held, err := openRegistryProgramImage(ctx, fileid.Self, image.Program)
	if err != nil {
		return nil, image, err
	}
	if applicationV3HeldKey(held) != image.FileKey || held.Code != image.Code || held.Proof != image.Proof {
		_ = held.Close()
		return nil, image, errors.New("identity:changed")
	}
	digest, err := oasetup.RegistryHeldImageSHA256(ctx, held)
	if err != nil {
		_ = held.Close()
		return nil, image, err
	}
	image.ImageSHA256 = digest
	return held, image, nil
}

// observeRegistrationImage performs the existing Identity owners' real file and
// platform-signature reads. A supported negative signature result remains an
// observation of an unverified initial legacy image; an accepted prior image's
// contradictory evidence becomes changed and never broadens eligibility.
func observeRegistrationImage(ctx context.Context, program string, prior *applicationV3Source) (registration.Verification, string, *applicationV3Source) {
	verification, reason, source, _ := observeRegistrationImageStanding(ctx, program, prior)
	return verification, reason, source
}

// observeRegistrationImageStanding is observeRegistrationImage that also
// reports ours (observeRegistryImageStanding) for the image it observed.
func observeRegistrationImageStanding(ctx context.Context, program string, prior *applicationV3Source) (registration.Verification, string, *applicationV3Source, bool) {
	key, code, proof, ours, verifyErr := observeRegistryImageStanding(ctx, program)
	verification, reason, source := registrationImageVerdict(ctx, program, prior, key, code, proof, verifyErr)
	return verification, reason, source, ours && source != nil
}

// registrationImageVerdict is observeRegistrationImage's reading of one
// observation.
func registrationImageVerdict(ctx context.Context, program string, prior *applicationV3Source, key string, code identity.Code, proof identity.Proof, verifyErr error) (registration.Verification, string, *applicationV3Source) {
	if verifyErr != nil {
		if errors.Is(verifyErr, os.ErrNotExist) {
			return registration.VerificationMissing, "identity:missing", nil
		}
		if key != "" && errors.Is(verifyErr, identity.ErrUnimplemented) {
			return registration.VerificationUnverified, "platform:unverified", &applicationV3Source{Program: program, FileKey: key, Code: code, Proof: proof}
		}
		return 0, "identity:unavailable", nil
	}
	if runtime.GOOS == "windows" && !registrationProgramCodeAccepted(code, proof) && proof != identity.ProofInvalid {
		return 0, "identity:unavailable", nil
	}
	source := &applicationV3Source{Program: program, FileKey: key, Code: code, Proof: proof}
	if prior != nil && prior.FileKey != key {
		return registration.VerificationChanged, "identity:changed", source
	}
	if runtime.GOOS == "windows" && prior != nil {
		if prior.Code != code || prior.Proof != proof {
			return registration.VerificationChanged, "identity:changed", source
		}
		if prior.Proof == identity.ProofUnsigned && prior.ImageSHA256 == "" {
			return registration.VerificationChanged, "identity:unpinned", source
		}
	}
	if prior != nil && prior.Code.Trusted && !newlyReadDevPublisher(prior.Code, code, proof) && (proof != identity.ProofBound || !code.Trusted || prior.Code.Subject != code.Subject || prior.Code.Issuer != code.Issuer || prior.Code.TeamID != code.TeamID) {
		return registration.VerificationChanged, "identity:changed", source
	}
	if prior != nil && prior.ImageSHA256 != "" {
		// A write in place can preserve the FileKey. Keep the expected bytes
		// and refuse to observe the image as current if they no longer match.
		source.ImageSHA256 = prior.ImageSHA256
		source.MachineCore = prior.MachineCore
		held, err := recaptureProgramKeepImage(ctx, *source)
		if err != nil {
			switch {
			case errors.Is(err, os.ErrNotExist):
				return registration.VerificationMissing, "identity:missing", nil
			case errors.Is(err, errKeptProgramImageChanged):
				return registration.VerificationChanged, "identity:changed", source
			default:
				return 0, "identity:unavailable", nil
			}
		}
		if err := held.Close(); err != nil {
			return 0, "identity:unavailable", nil
		}
	}
	if proof == identity.ProofBound && code.Trusted {
		return registration.VerificationVerified, "", source
	}
	return registration.VerificationUnverified, "identity:unverified", source
}

// newlyReadDevPublisher reports a trusted record that names no publisher and
// a reading of the same file that names its listed development publisher.
func newlyReadDevPublisher(prior, code identity.Code, proof identity.Proof) bool {
	return prior.Trusted && prior.Subject == "" && prior.Issuer == "" && prior.TeamID == "" && prior.DevKeyID == "" &&
		proof == identity.ProofBound && code.Trusted && code.DevKeyID != ""
}

func holdChangedProviderObservation(ctx context.Context, prior *applicationV3Source) (*oasetup.HeldApplicationManifest, string) {
	if runtime.GOOS != "windows" || prior == nil {
		return nil, ""
	}
	held, digest, err := captureReturnedProviderImage(ctx, prior.Program)
	if err != nil {
		return nil, ""
	}
	if reason := observedProviderChangeReason(held, digest, *prior); reason != "" {
		return held, reason
	}
	_ = held.Close()
	return nil, ""
}

// sameShippedPublisher reports two verdicts of one product: on macOS the
// same Apple-anchored team and signing identifier, elsewhere the same
// publisher subject and issuer.
func sameShippedPublisher(a, b identity.Code) bool {
	if a.TeamAnchored || b.TeamAnchored {
		return sameAppleTeam(a, b) && a.Product != "" && a.Product == b.Product
	}
	return a.Trusted && b.Trusted && !a.Catalog && !b.Catalog && a.Subject != "" && a.Issuer != "" && a.CommonName != "" &&
		a.Subject == b.Subject && a.Issuer == b.Issuer && a.TeamID == b.TeamID &&
		a.Organization == b.Organization && a.CommonName == b.CommonName && a.Country == b.Country &&
		a.SerialNumber == b.SerialNumber && a.Jurisdiction == b.Jurisdiction
}

// sameAppleTeam reports two trusted Apple-anchored verdicts of one team.
func sameAppleTeam(a, b identity.Code) bool {
	return a.Trusted && b.Trusted && a.TeamAnchored && b.TeamAnchored && a.TeamID != "" && a.TeamID == b.TeamID
}

// samePriorPublisher reports the same maker of a recorded prior image and
// a new one: on macOS the same Apple-anchored team, whatever the signing
// identifier, elsewhere sameShippedPublisher. A record written before 0.9.0
// carries no subject attributes past Subject, Issuer and TeamID; that prior
// matches by the comparison its release made.
func samePriorPublisher(prior, code identity.Code) bool {
	if prior.TeamAnchored || code.TeamAnchored {
		return sameAppleTeam(prior, code)
	}
	if prior.CommonName == "" && prior.Organization == "" {
		return prior.Trusted && code.Trusted && !prior.Catalog && !code.Catalog && prior.Subject != "" && prior.Issuer != "" &&
			prior.Subject == code.Subject && prior.Issuer == code.Issuer && prior.TeamID == code.TeamID
	}
	return sameShippedPublisher(prior, code)
}

func shippedPublisherContinuous(prior *applicationV3Source, code identity.Code, proof identity.Proof, runtimeCode identity.Code, runtimeProof identity.Proof) bool {
	continuous := func(old identity.Code) bool {
		return proof == identity.ProofBound && sameShippedPublisher(old, code)
	}
	if runtime.GOOS == "windows" && prior != nil && prior.Proof == identity.ProofUnsigned {
		return false
	}
	if prior != nil && prior.Code.Trusted && !continuous(prior.Code) {
		return false
	}
	if (code.Trusted || runtimeCode.Trusted) && (runtimeProof != identity.ProofBound || !continuous(runtimeCode)) {
		return false
	}
	return true
}

func (p *runtimeProviders) adoptProgramRegistrations(ctx context.Context) error {
	// Records naming OA tools of a removed installation folder are repaired
	// first, so adoption reads them at the running installation's tools.
	p.repairMovedInstall(ctx)
	// A package that declares a name of a removed program takes over its
	// registration before adoption reads the package.
	p.takePackageNamesOver(ctx)
	if p.registrationDirectory == nil {
		return nil
	}
	d := p.registrationDirectory()
	if d == nil {
		return nil
	}
	if !d.lock(ctx) {
		return ctx.Err()
	}
	if d.v3 == nil {
		d.unlock()
		return nil
	}
	d.v3.describe = p.describeProgramRegistrations
	d.v3.hostStanding = p.shippedProvider
	d.programConfigManaged = p.managedProviderConfigProof
	d.programsChanged = func() {
		p.requestProgramReview()
		p.refreshProgramRegistrations(context.Background())
	}
	d.wakeProgramObservers = func() error {
		if err := p.refreshProgramRegistrationsChecked(); err != nil {
			return err
		}
		p.requestProgramReview()
		return nil
	}
	d.localEngineHostsChanged = func() { p.notify("registry migrated") }
	d.unlock()
	if err := p.discoverProviderRegistrations(ctx, d, false); err != nil {
		return err
	}
	// Words of an earlier line move to the package facet that serves them,
	// once both registrations exist.
	p.movePackageWords(ctx)
	return nil
}

// declarationFacetDigest is one declaration's registration spec and the
// digest adoption records for each of its facets.
func declarationFacetDigest(file providerFile) (registration.RegistrationSpec, string, error) {
	_, individual, err := legacyRegistrationSpec(file)
	if err != nil {
		return registration.RegistrationSpec{}, "", err
	}
	//unchecked: a spec past the @3 encoded bound encodes as nil; oldBytes still carries the whole legacy file
	encoded, _ := registrationEncoded(registration.EncodeRegistrationSpec, &individual)
	oldBytes, err := registrationJSON(struct {
		File     providerFile
		Source   string
		Disabled bool
	}{file, file.Source, file.Disabled})
	if err != nil {
		return registration.RegistrationSpec{}, "", err
	}
	return individual, applicationV3Hash(append(append(encoded, oldBytes...), []byte(file.Source)...)), nil
}

// registrationUnavailable is a discovery edit the registration owner could
// not take, as while the startup host adoption holds every registry writer.
type registrationUnavailable struct{ reason string }

func (e *registrationUnavailable) Error() string { return "registration migration: " + e.reason }

func (p *runtimeProviders) discoverProviderRegistrations(ctx context.Context, d *applicationDirectory, installationOnly bool) error {
	p.productDeclarationsContext(ctx)
	canonical, removals, _, err := d.programProviderSnapshot(ctx)
	if err != nil {
		return err
	}
	p.mu.Lock()
	var sourceEvidence providerReadEvidence
	files, _, _, err := p.readInputsWithDisabledObserved(true, &sourceEvidence, removals...)
	p.mu.Unlock()
	if err != nil {
		return err
	}
	type incoming struct {
		spec             registration.RegistrationSpec
		files            []providerFile
		discoveredEngine bool
	}
	grouped := map[string]incoming{}
	for _, file := range files {
		unregistered := file.Source == declarationSourceInstallation && slicesIndexProvider(canonical, file.Declaration.Name) < 0
		newEngine := unregistered && (p.awaitsApproval(file) || p.imageDecidesStanding(file))
		// A person's off list holds an undiscovered engine outside the
		// index. Turn on can then remove just that holder. An installation
		// pass takes only the installation's declarations the Registry
		// lacks: an engine that waits for the Keep, and one with product
		// standing that registers at once (shipped engine discovery ruling).
		// It also reads a registered engine package again: a replaced
		// program or declaration is a new generation, an unchanged one is
		// kept.
		if newEngine && file.Disabled || installationOnly && (!unregistered && file.PackageRoot == "" || file.Disabled) {
			continue
		}
		key, spec, err := legacyRegistrationSpec(file)
		if err != nil {
			p.report(err)
			continue
		}
		group, ok := grouped[key]
		if !ok {
			group.spec = spec
		} else {
			group.spec.Providers = append(group.spec.Providers, spec.Providers...)
			group.spec.Servers = append(group.spec.Servers, spec.Servers...)
			group.spec.Remotes = append(group.spec.Remotes, spec.Remotes...)
		}
		group.files = append(group.files, file)
		group.discoveredEngine = group.discoveredEngine || newEngine
		grouped[key] = group
	}
	var unresolved []shippedImageReviewCandidate
	updated := false
	defer func() {
		if updated && p.shippedImageUpdated != nil {
			p.shippedImageUpdated()
		}
	}()
	collectUnresolved := func(key, revision, cause string) {
		if cause == "shipped:outside" {
			return
		}
		unresolved = append(unresolved, shippedImageReviewCandidate{key, revision, cause})
	}
	for _, key := range slices.Sorted(maps.Keys(grouped)) {
		group := grouped[key]
		if d.registrationImportHeld(ctx, key) {
			// A set-aside record keeps what it held back: a removal, or a
			// program the person disabled (registry_v3_set_aside.go).
			p.report(errors.New("registration migration: " + key + " waits for its set-aside record"))
			continue
		}
		// Legacy fields retain their original admission bounds. A complete spec
		// beyond @3's bound remains a compatibility-only state in this same CAS.
		raw, err := registrationJSON(group.spec)
		if err != nil {
			return err
		}
		compatibility, _ := json.Marshal(group.files)
		inputDigest := applicationV3Hash(append(raw, compatibility...))
		incomingSources := map[registration.FacetReference]registration.Source{}
		incomingDigests := map[registration.FacetReference]string{}
		incomingFiles := map[registration.FacetReference]providerFile{}
		for _, file := range group.files {
			individual, digest, err := declarationFacetDigest(file)
			if err != nil {
				return err
			}
			for _, facet := range registrationReferences(individual) {
				incomingSources[facet] = registrationLegacySource(file.Source)
				incomingDigests[facet] = digest
				incomingFiles[facet] = file
			}
		}
		state := registration.StateDisabled
		for _, file := range group.files {
			if !file.Disabled {
				state = registration.StateEnabled
			}
		}
		source := registration.SourceOperator
		switch group.files[0].Source {
		case declarationSourceInstallation:
			source = registration.SourceInstallation
		case declarationSourceProduct:
			source = registration.SourceProductRecord
		}
		candidate := registration.Registration{Key: key, Spec: group.spec, Source: source, State: state, IdentityEvidence: registration.IdentityEvidenceNone, Accepted: registrationTime(d.now()), Verified: registrationTime(d.now()), Verification: registration.VerificationUnverified, VerificationReason: "identity:none", Applications: []registration.ApplicationReading{}, Described: []registration.ServiceState{}}
		if stamp := group.files[0].DeclaredAt; stamp > 0 {
			candidate.Accepted = registrationTime(time.UnixMilli(stamp))
		}
		var image *applicationV3Source
		var changedHold *oasetup.HeldApplicationManifest
		var changedReason string
		var imageRecheck, imageClose func() error
		shippedRebind := false
		coreRebind := false
		shippedCause := "identity:unavailable"
		var shippedAdmission shippedImageAdmission
		// imageOurs is the observed image's own standing: bound, trusted
		// and signed by the running OpenAbstractions' signer. A package
		// root outside the protected engines folder stands only with it.
		imageOurs := false
		awaits := func(f providerFile) bool {
			return p.awaitsApproval(f) || p.imageDecidesStanding(f) && !imageOurs
		}
		prior, observedRevision, err := d.programImage(ctx, key)
		if err != nil {
			return err
		}
		retainedWithoutImage := observedRevision != "" && (prior == nil || prior.FileKey == "") &&
			slices.ContainsFunc(group.files, func(file providerFile) bool { return windowsLocalProviderProgram(file.Declaration) })
		switch {
		case retainedWithoutImage:
			// An already registered locator cannot approve the next file
			// seen there. Unknown history supplies no prior image either.
			candidate.VerificationReason = "identity:unavailable"
			if programImageMissing(group.spec.Program) {
				candidate.Verification = registration.VerificationMissing
				candidate.VerificationReason = "identity:missing"
			}
		case group.spec.Program != "":
			candidate.Verification, candidate.VerificationReason, image, imageOurs = observeRegistrationImageStanding(ctx, group.spec.Program, prior)
			if candidate.Verification == registration.VerificationChanged {
				changedReason = candidate.VerificationReason
				if runtime.GOOS == "windows" {
					changedHold, changedReason = holdChangedProviderObservation(ctx, prior)
					if changedHold == nil {
						continue
					}
					candidate.VerificationReason = changedReason
				}
				observe := p.observeShippedImage
				var verification registration.Verification
				var shipped *applicationV3Source
				var recheck, close func() error
				if observe == nil {
					verification, shipped, recheck, close, shippedAdmission = observeShippedRegistrationImageCause(ctx, group.spec.Program, prior, p.engineImageStanding(group.spec.Program))
					shippedCause = shippedAdmission.cause
				} else {
					verification, shipped, recheck, close = observe(ctx, group.spec.Program, prior)
					shippedAdmission.ordinary = shipped != nil
				}
				if shipped != nil {
					candidate.Verification, candidate.VerificationReason, image = verification, "", shipped
					if verification == registration.VerificationUnverified {
						candidate.VerificationReason = "identity:unverified"
					}
					imageRecheck, imageClose, shippedRebind = recheck, close, true
				}
			}
			// The installation pass pins a first image that has product
			// standing, and one that waits for the person's Keep: the pin
			// records which image waits. Any other program takes no pin
			// here and goes to its review.
			if prior == nil && image != nil && candidate.Verification != registration.VerificationChanged &&
				!slices.ContainsFunc(group.files, func(f providerFile) bool {
					return f.Source != declarationSourceInstallation ||
						!awaits(f) && (!p.shippedProvider(f) || p.imageDecidesStanding(f) && !imageOurs)
				}) {
				held, pinned, err := pinFirstUnsignedRegistrationImage(ctx, *image)
				if err != nil {
					p.report(errors.New("registration migration: " + key + ": " + err.Error()))
					continue
				}
				if held != nil {
					image = &pinned
					imageRecheck = func() error { return held.Recheck(ctx) }
					imageClose = held.Close
				}
			}
			if candidate.Verification == 0 {
				p.report(errors.New(candidate.VerificationReason))
				continue
			}
			candidate.Verified = registrationTime(d.now())
			if image != nil {
				candidate.IdentityEvidence = registration.IdentityEvidenceProgram
			}
		}
		if source == registration.SourceProductRecord {
			candidate.ProductName = group.files[0].DeclaredBy
		}
		closeImages := func() {
			if changedHold != nil {
				_ = changedHold.Close()
			}
			if imageClose != nil {
				if err := imageClose(); err != nil {
					p.report(err)
				}
			}
		}
		editCtx := ctx
		var release, finish func()
		if group.discoveredEngine {
			editCtx, finish = p.beginHostAuthorityEdit(ctx, "")
			if finish == nil {
				closeImages()
				return errHostAdoptionActive
			}
			var open bool
			release, open = p.lockRegistrationEdit(editCtx)
			if !open {
				finish()
				closeImages()
				return errors.New("registration discovery: provider owner is closing")
			}
		}
		out := d.editProgramRegistrationWithFence(editCtx, release, func(s *applicationV3Registrations, _ map[string]applicationV3Registration) (registration.Change, error) {
			coreRebind = false
			old, exists := s.programRecord(key)
			if changedHold != nil && (!exists || s.programSources[key] != *prior || changedHold.Recheck(ctx) != nil) {
				return registration.Change{Outcome: registration.OutcomeConflict, Reason: "identity:changed"}, nil
			}
			if exists {
				spec, err := s.programSpec(ctx, key, s.entries)
				if err != nil {
					return registration.Change{}, err
				}
				old.Spec = spec
			}
			var off map[string]bool
			deferEngine := false
			if group.discoveredEngine {
				var err error
				off, _, err = p.disabledDeclarations()
				if err != nil {
					return registration.Change{}, err
				}
				if exists && len(off) > 0 {
					priorFiles, err := s.projectProgramProviders(ctx, key)
					if err != nil {
						return registration.Change{}, err
					}
					for _, prior := range priorFiles {
						if name := prior.Declaration.Name; off[name] && prior.explicitOperator {
							if !sourceEvidence.offListHoldsProvider(ctx, prior, true) {
								delete(off, name)
							}
						}
					}
				}
				deferEngine = exists && (old.State == registration.StateDisabled ||
					slices.ContainsFunc(registrationReferences(old.Spec), func(facet registration.FacetReference) bool {
						return registrationConditionOf(s, key, facet).Disabled ||
							facet.Kind != registration.FacetKindApplication && off[facet.Name]
					}))
				if installationOnly && deferEngine {
					return registration.Change{Outcome: registration.OutcomeConflict, Reason: "registration:turned_off"}, nil
				}
			}
			sources := maps.Clone(s.programFacetSources[key])
			if sources == nil {
				sources = map[registration.FacetReference]registration.Source{}
			}
			digests := maps.Clone(s.programFacetDigests[key])
			if digests == nil {
				digests = map[registration.FacetReference]string{}
			}
			keptFiles := slices.Clone(s.programCompatibility[key])
			conditions := maps.Clone(s.programFacetConditions[key])
			if conditions == nil {
				conditions = map[registration.FacetReference]registrationFacetCondition{}
			}
			if exists {
				if old.Revision != observedRevision {
					return registration.Change{Outcome: registration.OutcomeConflict, Reason: "revision"}, nil
				}
				candidate.Spec = old.Spec
				candidate.State = old.State
				candidate.Accepted = old.Accepted
				candidate.Epoch = old.Epoch
				candidate.Revision = old.Revision
				if retainedWithoutImage {
					if s.programSources[key].FileKey != "" {
						return registration.Change{Outcome: registration.OutcomeConflict, Reason: "identity:changed"}, nil
					}
					candidate.Verified = old.Verified
					if old.Verification == registration.VerificationMissing {
						// Keep the durable absence. Inventory reports a
						// later visible file as unverified.
						candidate.Verification = old.Verification
						candidate.VerificationReason = old.VerificationReason
					}
				}
				if prior != nil && image == nil {
					candidate.IdentityEvidence = old.IdentityEvidence
				}
			}
			pendingRebind := false
			if shippedRebind && exists {
				if prior == nil || s.programSources[key] != *prior {
					return registration.Change{Outcome: registration.OutcomeConflict, Reason: "identity:changed"}, nil
				}
				coreRebind = shippedAdmission.recheckMachine != nil && machineCoreProviderSpec(group.spec) && s.canRebindMachineCoreProgram(key, old)
				if coreRebind || shippedAdmission.ordinary && s.canRebindShippedProgram(key, old, *image) {
					pendingRebind = s.programPending(key, old)
				} else {
					candidate.Verification, candidate.VerificationReason, image = registration.VerificationChanged, changedReason, nil
					shippedCause = "approval:pending"
				}
			}
			if imageRecheck != nil {
				if err := imageRecheck(); err != nil {
					return registration.Change{Outcome: registration.OutcomeConflict, Reason: "identity:changed"}, nil
				}
			}
			if coreRebind && shippedAdmission.recheckMachine() != nil {
				return registration.Change{Outcome: registration.OutcomeConflict, Reason: "identity:changed"}, nil
			}
			// A proven shipped image receives its installation's changed
			// declarations in this same pass: an upgrade replaces both, and the
			// runtime adopts once per start. The facet rule below keeps a
			// person's edit (empty digest) and the removal filter above keeps a
			// removed declaration out. A record whose image stays changed, by a
			// failed shipped proof or a review bound to the old image, keeps its
			// spec until the person's review renews the image.
			changed, needsKeep := !exists, false
			heldForReview := exists && (candidate.Verification == registration.VerificationChanged || pendingRebind)
			for _, facet := range registrationReferences(group.spec) {
				if heldForReview {
					continue
				}
				if exists && registrationHasFacet(old.Spec, facet) && (digests[facet] == "" || digests[facet] == incomingDigests[facet] && sources[facet] == incomingSources[facet]) {
					continue
				}
				file := incomingFiles[facet]
				newEngine := awaits(file) && (!exists || !registrationHasFacet(old.Spec, facet))
				if newEngine && (file.Disabled || off[facet.Name] || deferEngine) {
					if !exists {
						candidate.Spec = registrationWithoutFacet(candidate.Spec, facet)
					}
					continue
				}
				incoming := group.spec
				if file.PackageRoot != "" && exists && registrationHasFacet(old.Spec, facet) {
					// A package update keeps the person's words after the
					// package's new line.
					incoming = withPersonArguments(incoming, old.Spec, facet, previousPackageLine(keptFiles, facet.Name))
				}
				candidate.Spec = registrationReplaceFacet(candidate.Spec, incoming, facet)
				sources[facet] = incomingSources[facet]
				digests[facet] = incomingDigests[facet]
				changed = true
				needsKeep = needsKeep || newEngine
				conditions[facet] = registrationFacetCondition{Disabled: file.Disabled, Pending: newEngine}
				keptFiles = slices.DeleteFunc(keptFiles, func(old providerFile) bool {
					return old.Declaration.Name == file.Declaration.Name && old.Declaration.role() == file.Declaration.role()
				})
				keptFiles = append(keptFiles, file)
			}
			if !exists && registrationFacetCount(candidate.Spec) == 0 {
				return registration.Change{Outcome: registration.OutcomeConflict, Reason: "registration:turned_off"}, nil
			}
			if !changed && (!shippedRebind || image == nil) && old.Verification == candidate.Verification && old.VerificationReason == candidate.VerificationReason {
				return registration.Change{Outcome: registration.OutcomeConflict, Revision: old.Revision, Reason: "kept"}, nil
			}
			for other, v := range s.programs {
				if other == key {
					continue
				}
				for _, facet := range registrationReferences(candidate.Spec) {
					if registrationHasFacet(v.Spec, facet) {
						return registration.Change{Outcome: registration.OutcomeConflict, Reason: "source:precedence"}, nil
					}
				}
			}
			if changed {
				revision, err := applicationToken()
				if err != nil {
					return registration.Change{}, err
				}
				generation, err := applicationToken()
				if err != nil {
					return registration.Change{}, err
				}
				candidate.Revision = revision
				candidate.Epoch = generation
			}
			if needsKeep {
				for _, facet := range registrationReferences(candidate.Spec) {
					condition := conditions[facet]
					condition.Pending = true
					conditions[facet] = condition
				}
				if exists {
					candidate.Source = old.Source
				} else {
					candidate.Source = registration.SourceInstallation
				}
				candidate.State = registration.StatePendingApproval
				approval := s.lastServed(key, old, exists)
				if image != nil && *image != s.programSources[key] {
					approval = registrationProgramApproval{}
				}
				approval.Pending = true
				s.programApprovals[key] = approval
			}
			s.programs = maps.Clone(s.programs)
			s.keepProgramShape(key, candidate, candidate.Spec)
			s.programCompatibility[key] = keptFiles
			s.programDeclarers[key] = group.files[0].DeclaredBy
			s.programInputDigests[key] = inputDigest
			s.programFacetSources[key] = sources
			s.programFacetDigests[key] = digests
			s.programFacetConditions[key] = conditions
			if image != nil && candidate.Verification != registration.VerificationChanged {
				if coreRebind {
					s.rebindMachineCoreProgram(key, *image, shippedAdmission.machineDigest)
				} else if shippedRebind {
					s.rebindShippedProgram(key, *image)
				} else {
					s.keepProgramSource(key, *image)
				}
			}
			return registration.Change{Outcome: registration.OutcomeApplied, Revision: candidate.Revision}, nil
		})
		closeImages()
		if finish != nil {
			finish()
		}
		if out.Outcome == registration.OutcomeUnavailable {
			return &registrationUnavailable{reason: out.Reason}
		}
		if shippedRebind && image != nil && out.Outcome == registration.OutcomeApplied {
			updated = true
		}
		// The fallback owner rereads current revision and held identity before any
		// review. This notification runs after the directory CAS releases its lock.
		if candidate.Verification == registration.VerificationChanged {
			collectUnresolved(key, out.Revision, shippedCause)
		} else if out.Revision != "" && candidate.State == registration.StatePendingApproval && slices.ContainsFunc(group.files, providerFile.installationEngine) {
			collectUnresolved(key, out.Revision, "approval:pending")
		}
	}
	if installationOnly {
		if p.programReviewNeed != nil {
			for _, candidate := range unresolved {
				p.programReviewNeed(candidate.Key)
			}
		}
		return nil
	}
	if err := p.observeRetainedShippedPrograms(ctx, d, func(key string) bool { _, ok := grouped[key]; return ok }, collectUnresolved, func() { updated = true }); err != nil {
		return err
	}
	// A failed upgrade leaves the record as it was; its reads stay refused
	// until Setup declares the model host again.
	if err := d.upgradeModelHostContext(ctx, ownModelHost()); err != nil {
		p.report(err)
	}
	if p.shippedImagesUnresolved != nil {
		p.shippedImagesUnresolved(ctx, unresolved)
	}
	p.refreshProgramRegistrations(ctx)
	return nil
}

// PROGRAMs received directly through registry@3 need no legacy declaration
// file. Their complete shape and intent stay under the same registration CAS.
func (p *runtimeProviders) observeRetainedShippedPrograms(ctx context.Context, d *applicationDirectory, alreadyObserved func(string) bool, unresolved func(string, string, string), updated func()) error {
	rows, _, _, _, _, err := d.programRegistrationsFor(ctx, true)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if row.Spec.Program == "" || alreadyObserved(row.Key) {
			continue
		}
		prior, revision, err := d.programImage(ctx, row.Key)
		if err != nil {
			return err
		}
		verification, reason, _ := observeRegistrationImage(ctx, row.Spec.Program, prior)
		if verification != registration.VerificationChanged {
			continue
		}
		var changedHold *oasetup.HeldApplicationManifest
		changedReason := reason
		if runtime.GOOS == "windows" {
			changedHold, changedReason = holdChangedProviderObservation(ctx, prior)
			if changedHold == nil {
				continue
			}
			reason = changedReason
		}
		cause := "identity:unavailable"
		var image *applicationV3Source
		var recheck, close func() error
		var admission shippedImageAdmission
		if p.observeShippedImage != nil {
			verification, image, recheck, close = p.observeShippedImage(ctx, row.Spec.Program, prior)
			admission.ordinary = image != nil
		} else {
			verification, image, recheck, close, admission = observeShippedRegistrationImageCause(ctx, row.Spec.Program, prior, p.engineImageStanding(row.Spec.Program))
			cause = admission.cause
		}
		if image == nil {
			verification = registration.VerificationChanged
		} else {
			reason = ""
			if verification == registration.VerificationUnverified {
				reason = "identity:unverified"
			}
		}
		out := d.editProgramRegistration(ctx, func(s *applicationV3Registrations, _ map[string]applicationV3Registration) (registration.Change, error) {
			current, ok := s.programRecord(row.Key)
			if !ok || current.Revision != revision {
				return registration.Change{Outcome: registration.OutcomeConflict, Reason: "revision"}, nil
			}
			if changedHold != nil && (s.programSources[row.Key] != *prior || changedHold.Recheck(ctx) != nil) {
				return registration.Change{Outcome: registration.OutcomeConflict, Reason: "identity:changed"}, nil
			}
			spec, err := s.programSpec(ctx, row.Key, s.entries)
			if err != nil {
				return registration.Change{}, err
			}
			current.Spec = spec
			coreRebind := false
			if image != nil {
				if prior == nil || s.programSources[row.Key] != *prior {
					return registration.Change{Outcome: registration.OutcomeConflict, Reason: "identity:changed"}, nil
				}
				coreRebind = admission.recheckMachine != nil && s.canRebindMachineCoreProgram(row.Key, current)
				if !coreRebind && (!admission.ordinary || !s.canRebindShippedProgram(row.Key, current, *image)) {
					verification, reason, image, cause = registration.VerificationChanged, changedReason, nil, "approval:pending"
				}
			}
			if recheck != nil {
				if err := recheck(); err != nil {
					return registration.Change{Outcome: registration.OutcomeConflict, Reason: "identity:changed"}, nil
				}
			}
			if coreRebind && admission.recheckMachine() != nil {
				return registration.Change{Outcome: registration.OutcomeConflict, Reason: "identity:changed"}, nil
			}
			if image == nil && current.Verification == verification && current.VerificationReason == reason {
				return registration.Change{Outcome: registration.OutcomeConflict, Reason: "kept"}, nil
			}
			current.Verification, current.VerificationReason, current.Verified = verification, reason, registrationTime(d.now())
			s.keepProgramShape(row.Key, current, spec)
			if coreRebind {
				s.rebindMachineCoreProgram(row.Key, *image, admission.machineDigest)
			} else if image != nil {
				s.rebindShippedProgram(row.Key, *image)
			}
			return registration.Change{Outcome: registration.OutcomeApplied, Revision: current.Revision}, nil
		})
		if changedHold != nil {
			_ = changedHold.Close()
		}
		if close != nil {
			if err := close(); err != nil {
				p.report(err)
			}
		}
		if out.Outcome == registration.OutcomeUnavailable {
			return errors.New("registration observation: " + out.Reason)
		}
		if image != nil && out.Outcome == registration.OutcomeApplied {
			updated()
		}
		if image == nil {
			unresolved(row.Key, revision, cause)
		}
	}
	return nil
}
