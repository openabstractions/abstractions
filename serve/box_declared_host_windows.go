//go:build windows

package main

import (
	"context"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"path/filepath"

	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-storage/go/layout"
)

// errNoBoxProgram answers a box launch whose kept declaration names no
// program for its box (ruling 2026-12-04 A5-HOSTS 2). Its reason word is
// no_box_program.
var errNoBoxProgram = errors.New("This app declares no program for its box.")

// holdDeclaredBoxHost holds the program a declared box runs: box.host under
// the account's local application data, verified against its own signer
// exactly as enrollment verifies agent_host (A5-HOSTS 1). A box declaration
// without host, and no box declaration, answer errNoBoxProgram. OA reads only
// the pinned path and never searches for a program (A5-HOSTS 3). The caller
// owns the hold on success.
func holdDeclaredBoxHost(ctx context.Context, declaration *registrationwire.BoxDeclaration) (*oasetup.HeldApplicationManifest, applicationV3Source, error) {
	if declaration == nil || declaration.Host == nil {
		return nil, applicationV3Source{}, errNoBoxProgram
	}
	return holdDeclaredBoxHostPlacing(ctx, declaration, nil)
}

// holdDeclaredBoxHostPlacing is holdDeclaredBoxHost that first places the
// program from the declaration's host_download through fetch when it is
// absent or differs from the declared file. A program of ours that the
// signer check refuses is removed with its record and placed again, once.
func holdDeclaredBoxHostPlacing(ctx context.Context, declaration *registrationwire.BoxDeclaration, fetch boxProgramFetch) (*oasetup.HeldApplicationManifest, applicationV3Source, error) {
	if declaration == nil || declaration.Host == nil {
		return nil, applicationV3Source{}, errNoBoxProgram
	}
	local, err := layout.AccountData()
	if err != nil {
		return nil, applicationV3Source{}, err
	}
	return holdPlacingUnder(ctx, declaration, local, fetch, holdDeclaredBoxHostUnder)
}

// boxHostHold holds the declared host program under localData.
type boxHostHold func(ctx context.Context, host *registrationwire.AgentHost, localData string) (*oasetup.HeldApplicationManifest, applicationV3Source, error)

// holdPlacingUnder places the declared program under local when needed and
// holds it. Only the signer's refusal in a live start removes a program of
// ours with its record and places it again, once; a cancelled start or a
// check that could not finish leaves both in place.
func holdPlacingUnder(ctx context.Context, declaration *registrationwire.BoxDeclaration, local string, fetch boxProgramFetch, hold boxHostHold) (*oasetup.HeldApplicationManifest, applicationV3Source, error) {
	placed, err := placeDeclaredBoxProgram(ctx, declaration, local, fetch)
	if err != nil {
		complain("box:", err)
	}
	held, source, err := hold(ctx, declaration.Host, local)
	refused := err != nil && ctx.Err() == nil && errors.Is(err, errDeclaredHostSigner)
	if !refused || !(placed || hasBoxProgramRecord(local, declaration.Host)) {
		return held, source, err
	}
	removePlacedBoxProgram(local, declaration.Host)
	if placed {
		return held, source, err
	}
	again, placeErr := placeDeclaredBoxProgram(ctx, declaration, local, fetch)
	if !again {
		return held, source, errors.Join(err, placeErr)
	}
	held, source, err = hold(ctx, declaration.Host, local)
	if err != nil && ctx.Err() == nil && errors.Is(err, errDeclaredHostSigner) {
		removePlacedBoxProgram(local, declaration.Host)
	}
	return held, source, err
}

func holdDeclaredBoxHostUnder(ctx context.Context, host *registrationwire.AgentHost, localData string) (*oasetup.HeldApplicationManifest, applicationV3Source, error) {
	if !filepath.IsAbs(localData) || !pathAgentHost(host) {
		return nil, applicationV3Source{}, errors.New("box: invalid declared program pin")
	}
	return holdDeclaredVendor(ctx, filepath.Join(localData, filepath.FromSlash(host.Program)), host.Signer)
}
