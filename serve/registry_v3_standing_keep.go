package main

import (
	"fmt"
	"slices"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	hostdeclaration "github.com/openabstractions/abstraction-provider-modelhost/go/declaration"
)

// standingKeepCarries is "" when a typed re-registration of program key
// keeps the authority the record holds (RULING-2026-12-06-presenter-declarer
// item 1), and otherwise the condition that failed. The Presenter's start
// duty registers OA's own model host again after an upgrade with the
// installation's pinned engine; the person takes no action then. The
// record's authority carries to the new epoch when all of these hold:
//   - declaredBy declares every provider facet with standing: the program is
//     one OA ships under that name (shippedProgram) and declaredBy resolves,
//     by identity, to a component the table lists as its declarer;
//   - the record is enabled and nothing about it is pending or being
//     removed;
//   - the record is kept: the person's Keep names its current epoch, or the
//     upgrade's installer rebound the per-machine core image
//     (rebindMachineCoreProgram), which holds it under installer authority
//     with no Keep;
//   - the captured image is the image the record holds, so an image change
//     stays with its program review;
//   - each facet keeps its name and serve line apart from the engine
//     (standingWidensNothing).
//
// Every other re-registration waits for the person's Keep as before.
func (s *applicationV3Registrations) standingKeepCarries(p *runtimeProviders, key, declaredBy string, old registration.Registration, next registration.RegistrationSpec, image *applicationV3Source) string {
	prior := s.programSources[key]
	switch {
	case p == nil || image == nil:
		return "no image"
	case !machineCoreProviderSpec(next) || !machineCoreProviderSpec(old.Spec) || len(next.Providers) != len(old.Spec.Providers):
		return "facets changed"
	}
	for _, facet := range next.Providers {
		if !p.declaresWithStanding(declaredBy, next.Program, facet.Name) {
			return "declarer without standing for " + facet.Name
		}
	}
	if why := s.keptAsHeld(key, old, image, false); why != "" {
		return why
	}
	for _, facet := range next.Providers {
		i := slices.IndexFunc(old.Spec.Providers, func(v registration.ProviderFacet) bool { return v.Name == facet.Name })
		if i < 0 {
			return "facets changed"
		}
		if why := standingWidensNothing(old.Spec.Providers[i], facet, prior); why != "" {
			return facet.Name + " widens " + why
		}
	}
	return ""
}

// declaresWithStanding reports whether declaredBy, the bound caller's proven
// program, declares name for program with product standing: the declarer
// check of shippedProvider, with the admitted Panel and Presenter images
// alone resolving to their components (declarerComponent).
func (p *runtimeProviders) declaresWithStanding(declaredBy, program, name string) bool {
	f := providerFile{Version: providerFileVersion, Source: declarationSourceOperator, DeclaredBy: declaredBy,
		Declaration: providerDeclaration{Name: name, Program: program}}
	return p.shippedProgram(f) && (standingListsDeclarer(program, name, p.declarerComponent(f)) || p.packageDeclarer(f))
}

// standingWidensNothing is "" when next serves what kept serves with at
// most another engine, and otherwise the field that widens. Activation,
// endpoint, services, guarantees and required extensions are equal. The
// serve lines are identical once the --engine value, the --engine-arg values
// and the allowlist entries are taken out, and the runtime-written lender and
// key wrap flags at the exact values this runtime writes (hostArguments)
// count on neither side. The allowlist and the scoped models, config keys and
// resources add nothing kept lacks. The chat facet of a per-machine core
// model host may name the installation's chat config keys: the same check,
// machineCoreModelContext, grants them by its image whatever the facet
// lists. Engines and recipes follow the engine and the models.
func standingWidensNothing(kept, next registration.ProviderFacet, source applicationV3Source) string {
	switch {
	case next.Activation != kept.Activation:
		return "activation"
	case next.Endpoint != kept.Endpoint:
		return "endpoint"
	case !slices.Equal(next.Services, kept.Services):
		return "services"
	case !slices.Equal(next.Guarantees, kept.Guarantees):
		return "guarantees"
	case !slices.Equal(next.RequiredExtensions, kept.RequiredExtensions):
		return "required extensions"
	}
	keptLine, keptEntries := standingServeLine(kept.Arguments)
	nextLine, nextEntries := standingServeLine(next.Arguments)
	if !slices.Equal(keptLine, nextLine) {
		return fmt.Sprintf("arguments %q to %q", keptLine, nextLine)
	}
	keptPairs := standingPairs(keptEntries)
	for _, pair := range standingPairs(nextEntries) {
		if !slices.Contains(keptPairs, pair) {
			return "allowlist " + pair[0] + " " + pair[1]
		}
	}
	for _, m := range next.Models {
		if !slices.Contains(kept.Models, m) {
			return "model " + m.Model
		}
	}
	for _, k := range next.ConfigKeys {
		if !slices.Contains(kept.ConfigKeys, k) && !(machineCoreModelContext(source, next) && slices.Contains(hostdeclaration.ChatConfigKeys(), k)) {
			return "config key " + k
		}
	}
	for _, r := range next.Resources {
		if !slices.Contains(kept.Resources, r) {
			return "resource " + r
		}
	}
	return ""
}

// standingServeLine is a serve line without its engine, its engine
// arguments and the runtime-written lender and key wrap flags at their exact
// values, and the line's allowlist entries as flag and value pairs.
func standingServeLine(args []string) (line, entries []string) {
	rest, entries, _ := splitServeAllowlist(args)
	for i := 0; i < len(rest); i++ {
		if i+1 < len(rest) {
			pair := [2]string{rest[i], rest[i+1]}
			if pair[0] == argEngine || pair[0] == argEngineArg ||
				pair == [2]string{argResidency, residencyEndpoint} || pair == [2]string{argKeyWrap, keyWrapEndpoint} {
				i++
				continue
			}
		}
		line = append(line, rest[i])
	}
	return line, entries
}

// standingPairs is a flat flag and value list as pairs.
func standingPairs(flat []string) [][2]string {
	out := make([][2]string, 0, len(flat)/2)
	for i := 0; i+1 < len(flat); i += 2 {
		out = append(out, [2]string{flat[i], flat[i+1]})
	}
	return out
}

// keptAsHeld is "" when the record at key is enabled, nothing about it is
// pending or being removed, its image is neither changed nor missing, the
// person's Keep names its epoch (or the installer holds the per-machine core
// image with no Keep, or, with installed, the record is an installation's,
// which installing kept), and image is the image the record holds; otherwise
// the condition that failed.
func (s *applicationV3Registrations) keptAsHeld(key string, old registration.Registration, image *applicationV3Source, installed bool) string {
	approval := s.programApprovals[key]
	prior := s.programSources[key]
	switch {
	case image == nil:
		return "no image"
	case old.State != registration.StateEnabled || s.programPending(key, old) || approval.Removing:
		return "record not enabled or pending"
	case old.Verification != registration.VerificationVerified && old.Verification != registration.VerificationUnverified:
		return "record image " + old.Verification.String()
	case !(approval.KeptGeneration != "" && approval.KeptGeneration == old.Epoch) && !(prior.MachineCore && approval.KeptGeneration == "") &&
		!(installed && old.Source == registration.SourceInstallation && approval.KeptGeneration == ""):
		return "record not kept"
	case prior.FileKey == "" || prior.FileKey != image.FileKey || prior.Code != image.Code || prior.Proof != image.Proof ||
		prior.ImageSHA256 != "" && image.ImageSHA256 != "" && prior.ImageSHA256 != image.ImageSHA256:
		return "image differs from the held image"
	}
	return ""
}
