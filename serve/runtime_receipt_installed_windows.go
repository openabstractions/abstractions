package main

import (
	"github.com/openabstractions/abstractions/serve/internal/oasetup"

	"context"

	"errors"

	"os"
	"path/filepath"

	identity "github.com/openabstractions/abstraction-identity"
)

func readInstalledProviderPredecessor(ctx context.Context) (*predecessorProviderRoster, error) {
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	codes, err := oasetup.InstalledCoreProducts()
	if err != nil || len(codes) > 8 {
		return nil, oasetup.ErrProviderInstallPredecessor
	}
	return readProviderPredecessor(ctx, filepath.Dir(self), codes, oasetup.MsiProductInfoIn, oasetup.ReadProviderPredecessorFile, oasetup.ProviderPredecessorRuntimeFile)
}

func readProviderPredecessor(ctx context.Context, tools string, codes []string, info func(uintptr, string, string) (string, error), read func(string, string) ([]byte, error), image func(context.Context, string, string) (oasetup.InstalledRuntimeFile, error)) (*predecessorProviderRoster, error) {
	var incoming oasetup.ProviderInstallProduct
	var installedScope string
	installedCount := 0
	for _, scope := range [...]string{"machine", "user"} {
		for _, code := range codes {
			if ctx.Err() != nil || !oasetup.ProductCodePattern.MatchString(code) {
				return nil, oasetup.ErrProviderInstallPredecessor
			}
			registered, err := oasetup.ReadProviderInstallProduct(func(code, property string) (string, error) {
				return info(oasetup.ProviderInstallScope(scope), code, property)
			}, code)
			if errors.Is(err, oasetup.ErrorUnknownProduct) {
				continue
			}
			if err != nil {
				return nil, oasetup.ErrProviderInstallPredecessor
			}
			installedCount++
			if !identity.SamePathName(filepath.Join(registered.Root, "tools"), tools) {
				continue
			}
			if installedScope != "" {
				return nil, oasetup.ErrProviderInstallPredecessor
			}
			incoming, installedScope = registered, scope
		}
	}
	if installedCount > 1 {
		return nil, oasetup.ErrProviderInstallPredecessor
	}
	if installedScope == "" {
		return nil, nil
	}
	data, err := read(installedScope, incoming.Code)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	p, decodeErr := oasetup.DecodeProviderPredecessor(data)
	if err != nil || decodeErr != nil || p.Scope != installedScope || !p.Incoming.Same(incoming) || !p.Runtime.Valid() || ctx.Err() != nil {
		return nil, oasetup.ErrProviderInstallPredecessor
	}
	// The installer can commit the incoming Core before removing the old
	// one. Two live generations still cannot supply the account's cutoff.
	if _, err := info(oasetup.ProviderInstallScope(installedScope), p.Old.Code, "VersionString"); !errors.Is(err, oasetup.ErrorUnknownProduct) {
		return nil, oasetup.ErrProviderInstallPredecessor
	}
	current, err := image(ctx, installedScope, incoming.Root)
	if err != nil || current != p.Runtime || ctx.Err() != nil {
		return nil, oasetup.ErrProviderInstallPredecessor
	}
	return &predecessorProviderRoster{tools: filepath.Join(p.Old.Root, "tools"), installed: p.InstalledRoster()}, nil
}
