package main

import (
	"context"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"maps"
	"slices"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	hostdeclaration "github.com/openabstractions/abstraction-provider-modelhost/go/declaration"
)

// ownModelHost is the model host program 0.9.0 installed beside the runtime,
// for a kept registration that still names it; empty when none is there.
var ownModelHost = func() string { return siblingProgram(modelHostProgram) }

// upgradeModelHostContext names model_context and the Faster replies
// settings (hostdeclaration.ChatConfigKeys) on each chat facet of a kept
// registration of this installation's own model host that predates the key
// (declaration.ReadsContext; the declaration named it from 2026-11-10). The
// person kept that program, and Setup's next `models host` writes the same
// facet, so the record keeps its generation and its Keep. The read rule is
// written the way Keep writes it. Before this upgrade such a record stayed
// undesignated for its own setting after every update, and each load ran at
// Automatic.
func (d *applicationDirectory) upgradeModelHostContext(ctx context.Context, program string) error {
	if d == nil || program == "" || d.programConfigKeyKnown == nil || d.programConfigKeep == nil {
		return nil
	}
	var keys []string
	for _, key := range hostdeclaration.ChatConfigKeys() {
		if d.programConfigKeyKnown(key) {
			keys = append(keys, key)
		}
	}
	if len(keys) == 0 {
		return nil
	}
	var upgraded []string
	out := d.editProgramRegistration(ctx, func(s *applicationV3Registrations, _ map[string]applicationV3Registration) (registration.Change, error) {
		upgraded = nil
		for _, name := range s.programKeys() {
			record, ok := s.programs[name]
			source, has := s.programSources[name]
			approval := s.programApprovals[name]
			if !ok || !has || !oasetup.SamePrograms(source.Program, program) || record.State != registration.StateEnabled ||
				record.IdentityEvidence != registration.IdentityEvidenceProgram || approval.Pending || approval.Removing ||
				approval.KeptGeneration == "" || approval.KeptGeneration != record.Epoch ||
				record.Verification == registration.VerificationChanged || record.Verification == registration.VerificationMissing {
				continue
			}
			spec := record.Spec
			spec.Providers = slices.Clone(spec.Providers)
			changed := false
			for i, facet := range spec.Providers {
				if !hostdeclaration.ReadsContext(facet) {
					continue
				}
				for _, key := range keys {
					if !slices.Contains(spec.Providers[i].ConfigKeys, key) {
						spec.Providers[i].ConfigKeys = append(slices.Clone(spec.Providers[i].ConfigKeys), key)
						changed = true
					}
				}
			}
			if !changed || registrationSpecValid(spec) != "" {
				continue
			}
			revision, err := applicationToken()
			if err != nil {
				return registration.Change{}, err
			}
			if approval.Revision == record.Revision {
				approval.Revision = revision
				s.programApprovals[name] = approval
			}
			record.Revision = revision
			s.programs = maps.Clone(s.programs)
			s.keepProgramShape(name, record, spec)
			upgraded = append(upgraded, source.Program)
		}
		if len(upgraded) == 0 {
			return registration.Change{Outcome: registration.OutcomeConflict, Reason: "kept"}, nil
		}
		return registration.Change{Outcome: registration.OutcomeApplied}, nil
	})
	if out.Outcome != registration.OutcomeApplied {
		return nil
	}
	defer d.reconcileProviderConfigAttempt(ctx)
	for _, program := range upgraded {
		if err := d.programConfigKeep(ctx, program, keys); err != nil {
			return err
		}
	}
	return nil
}
