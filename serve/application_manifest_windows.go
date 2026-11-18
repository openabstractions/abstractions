//go:build windows

package main

import (
	"github.com/openabstractions/abstractions/serve/internal/oasetup"

	"context"
	"errors"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
)

// openTrustedApplicationImage reuses the exact native read-only image hold for
// a service-owned child without requiring an application manifest declaration.
func openTrustedApplicationImage(ctx context.Context, peer fileid.Peer, program string) (_ *oasetup.HeldApplicationManifest, err error) {
	h, err := oasetup.OpenHeldApplicationImage(ctx, peer, program)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, h.Close())
		}
	}()
	h.Code, h.Proof, err = identity.VerifyFile(h.Program, nil)
	if err != nil {
		return nil, err
	}
	if !h.Code.Trusted || h.Proof != identity.ProofBound {
		return nil, errors.New("application image: program signature not trusted")
	}
	if err = h.Recheck(ctx); err != nil {
		return nil, err
	}
	h.ShareDeletion()
	return h, nil
}
