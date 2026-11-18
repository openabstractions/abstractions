package main

import (
	"context"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
)

// A legacy write either retains this exact source or, for the first
// registration at the locator, publishes the held first image.
type legacyProgramImageEdit struct {
	key, revision, program string
	source                 applicationV3Source
	first                  *applicationV3Source
	held                   activationImageHold
}

func (d *applicationDirectory) captureLegacyProgramEditImage(ctx context.Context, key, program string, firstAllowed bool) (legacyProgramImageEdit, string) {
	proof := legacyProgramImageEdit{key: key, program: program}
	source, revision, err := d.programImage(ctx, key)
	if err != nil {
		return proof, programUnverifiedReason
	}
	proof.revision = revision
	if revision != "" || !firstAllowed {
		if source == nil || source.FileKey == "" || source.Program != program {
			return proof, programUnverifiedReason
		}
		proof.source = *source
		var why string
		proof.held, why = d.holdSavedProviderImage(ctx, *source)
		return proof, why
	}
	held, err := openRegistryProgramImage(ctx, fileid.Self, program)
	if errors.Is(err, os.ErrNotExist) {
		// The legacy missing declaration has no image and carries no approval.
		return proof, ""
	}
	if errors.Is(err, errRegistryProgramInvalidSignature) {
		return proof, programChangedReason
	}
	if err != nil {
		return proof, programUnverifiedReason
	}
	proof.held = held
	proof.first = &applicationV3Source{Program: program, FileKey: applicationV3HeldKey(held), Code: held.Code, Proof: held.Proof}
	if held.Proof == identity.ProofUnsigned {
		proof.first.ImageSHA256, err = oasetup.RegistryHeldImageSHA256(ctx, held)
		if err != nil {
			return proof, programUnverifiedReason
		}
	}
	return proof, ""
}

func (proof legacyProgramImageEdit) close() {
	if proof.held != nil {
		_ = proof.held.Close()
	}
}

func (proof legacyProgramImageEdit) recheck(ctx context.Context, s *applicationV3Registrations) string {
	if proof.key == "" {
		return ""
	}
	row, exists := s.programRecord(proof.key)
	if exists != (proof.revision != "") || row.Revision != proof.revision || s.programSources[proof.key] != proof.source {
		return "revision"
	}
	if row.Verification == registration.VerificationChanged {
		return programChangedReason
	}
	if row.Verification == registration.VerificationMissing ||
		proof.held == nil && !programImageMissing(proof.program) ||
		proof.held != nil && proof.held.Recheck(ctx) != nil {
		return programUnverifiedReason
	}
	if proof.source.MachineCore {
		held, ok := proof.held.(*oasetup.HeldApplicationManifest)
		if !ok {
			return programUnverifiedReason
		}
		err := validateRetainedMachineCoreImage(ctx, held, proof.source.ImageSHA256)
		if errors.Is(err, errKeptProgramImageChanged) {
			return programChangedReason
		}
		if err != nil {
			return programUnverifiedReason
		}
	}
	return ""
}

func legacyProgramImageRefusal(why string) wire.DeclarationChange {
	outcome := wire.DeclarationEditOutcomeUnavailable
	if why == programChangedReason || why == "revision" {
		outcome = wire.DeclarationEditOutcomeConflict
	} else {
		why = programUnverifiedReason
	}
	return wire.DeclarationChange{Outcome: outcome, Reason: why}
}
