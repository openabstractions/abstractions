package main

import (
	"context"
	"errors"
	"path/filepath"

	"github.com/openabstractions/abstraction-facade/go/programfiles"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/nativecli"
)

// holdInstalledHostFiles holds the app manifest and the host program open,
// with no link followed, and the host's folder, for the registration made
// while they are held. release lets them go.
func holdInstalledHostFiles(ctx context.Context, manifest, host string) (release func() error, err error) {
	held, err := nativecli.OpenSource(ctx, manifest)
	if err != nil {
		return nil, err
	}
	directory, err := programfiles.HoldDirectory(filepath.Dir(host))
	if err != nil {
		return nil, errors.Join(err, held.Close())
	}
	input, err := nativecli.OpenSource(ctx, host)
	if err != nil {
		return nil, errors.Join(err, held.Close(), directory.Release())
	}
	return func() error { return errors.Join(input.Close(), directory.Release(), held.Close()) }, nil
}
