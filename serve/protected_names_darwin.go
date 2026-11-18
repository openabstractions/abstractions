package main

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"sync"
	"syscall"

	identity "github.com/openabstractions/abstraction-identity"
)

// runtimeTeamID reads the running runtime's own Team ID through
// SecCodeCopySelf: the Team ID of its valid signature anchored to Apple, or
// "" when it has none (a preview signed ad hoc, or unsigned). Tests replace
// it.
var runtimeTeamID = sync.OnceValues(identity.SelfTeamID)

// heldTeamCheck checks held's image against the code requirement of the
// runtime's team: anchored to Apple, leaf OU equal to team, strict
// validation of every architecture. Tests replace it.
var heldTeamCheck = func(held *heldApplicationManifest, team string) error {
	f := held.file
	if f == nil {
		f = held.image.File()
	}
	if f == nil {
		return errors.Join(errImageUntrusted, errors.New("applications: no image is held"))
	}
	err := identity.HeldFileHasTeam(f, team)
	if errors.Is(err, identity.ErrTeamRequirement) {
		return errors.Join(errImageUntrusted, err)
	}
	return err
}

// uncheckedOnce logs once that this runtime leaves protected names
// unchecked.
var uncheckedOnce sync.Once

// protectedNameTrust reports nil when held's bytes are vouched for: a valid
// signature anchored to Apple with the runtime's own Team ID, or bytes equal
// to a program of the runtime's admin-owned install, or bytes a
// machine-owned catalog lists. A runtime without a Team ID and without an
// admin-owned install admits as before, with one log line.
func protectedNameTrust(ctx context.Context, held *heldApplicationManifest) error {
	team, err := runtimeTeamID()
	if err != nil {
		return err
	}
	teamErr := error(nil)
	if team != "" && held != nil {
		if teamErr = heldTeamCheck(held, team); teamErr == nil {
			return nil
		}
	}
	tools, _ := runtimeInstallFolders()
	if team == "" && (tools == "" || machineOwnedFolder(tools) != nil) {
		uncheckedOnce.Do(func() {
			slog.Warn("applications: this runtime carries no Developer ID Application signature and has no admin-owned install, so protected names are unchecked; a Mac preview's recorded limit")
		})
		return nil
	}
	if held == nil || held.program == "" {
		return errors.Join(errImageUntrusted, errors.New("applications: no image is held"))
	}
	if err := programBytesVouched(ctx, held.program); err == nil || readingOf(err) != trustKnownUntrusted {
		return err
	}
	if teamErr != nil && readingOf(teamErr) != trustKnownUntrusted {
		return teamErr
	}
	return errors.Join(errImageUntrusted, errors.New("applications: the image carries neither the runtime's Team ID nor vouched bytes"))
}

// holdTrustImage holds program's image, without following a final link,
// for the trust check of an image that need not carry a sealed manifest.
func holdTrustImage(_ context.Context, program string) (*heldApplicationManifest, error) {
	f, err := os.OpenFile(program, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, errors.Join(errImageUntrusted, errors.New("applications: the program is not a regular file"), err)
	}
	return &heldApplicationManifest{file: f, program: program}, nil
}

// programImageTrust is the trust check of program's image, read for the
// check. A missing image is known untrusted.
func programImageTrust(ctx context.Context, program string) error {
	held, err := holdTrustImage(ctx, program)
	if errors.Is(err, fs.ErrNotExist) {
		return errors.Join(errImageUntrusted, err)
	}
	if err != nil {
		return err
	}
	defer func() { _ = held.Close() }()
	return protectedNameTrust(ctx, held)
}

// agentImageVouched is the trust check of a verified agent image: its digest,
// read through the held descriptor, or its signature.
func agentImageVouched(ctx context.Context, image applicationAgentImage) error {
	if bytesVouched(ctx, image.Hash, image.imageSize) == nil {
		return nil
	}
	return programImageTrust(ctx, image.Program)
}
