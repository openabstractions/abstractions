//go:build windows

package main

import (
	"context"
	"errors"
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
func holdDeclaredBoxHost(ctx context.Context, declaration *registrationwire.BoxDeclaration) (*heldApplicationManifest, applicationV3Source, error) {
	if declaration == nil || declaration.Host == nil {
		return nil, applicationV3Source{}, errNoBoxProgram
	}
	local, err := layout.AccountData()
	if err != nil {
		return nil, applicationV3Source{}, err
	}
	return holdDeclaredBoxHostUnder(ctx, declaration.Host, local)
}

func holdDeclaredBoxHostUnder(ctx context.Context, host *registrationwire.AgentHost, localData string) (*heldApplicationManifest, applicationV3Source, error) {
	if !filepath.IsAbs(localData) || !pathAgentHost(host) {
		return nil, applicationV3Source{}, errors.New("box: invalid declared program pin")
	}
	return holdDeclaredVendor(ctx, filepath.Join(localData, filepath.FromSlash(host.Program)), host.Signer)
}
