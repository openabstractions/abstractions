package main

import (
	"errors"
	"os"

	identity "github.com/openabstractions/abstraction-identity"
)

// placedHelperHasSigner checks the held placed file against the Developer
// ID Application requirement of signer's team and signing identifier. Tests
// replace it.
var placedHelperHasSigner = func(f *os.File, signer helperSigner) error {
	return identity.HeldFileHasTeamIdentifier(f, signer.Team, signer.Identifier)
}

// heldImageSigner reads the held image's Developer ID Application team and
// signing identifier; nil for an image without one or when it cannot be
// read. Tests replace it.
var heldImageSigner = func(f *os.File) *helperSigner {
	team, identifier, err := identity.HeldFileSigner(f)
	if err != nil || team == "" || identifier == "" {
		return nil
	}
	return &helperSigner{Team: team, Identifier: identifier}
}

// placedHelperRuntimeTeam checks the held placed file against the code
// requirement of the runtime's own team, Developer ID team alone. A runtime
// without a team proves no placed file. Tests replace it.
var placedHelperRuntimeTeam = func(f *os.File) error {
	team, err := runtimeTeamID()
	if err != nil {
		return err
	}
	if team == "" {
		return errors.New("moved helper: the runtime carries no team to check the placed file against")
	}
	return identity.HeldFileHasTeam(f, team)
}
