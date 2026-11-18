//go:build linux

package main

import (
	"context"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"

	"github.com/openabstractions/abstraction-identity/fileid"
)

// openMessageStartHeld holds the image with its detached signature and
// admits a signed one.
func openMessageStartHeld(ctx context.Context, program string) (*oasetup.HeldApplicationManifest, error) {
	held, err := oasetup.OpenHeldApplicationImage(ctx, fileid.Self, program)
	if err != nil {
		return nil, err
	}
	if !held.Signed {
		return nil, errors.Join(errors.New("message start: the program has no standing signature"), held.Close())
	}
	return held, nil
}
