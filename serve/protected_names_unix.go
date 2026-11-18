//go:build darwin || linux

package main

import (
	"context"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"

	"golang.org/x/sys/unix"
)

// transientTrustCause reports a file another process holds or is
// replacing, which the trust check reads again.
func transientTrustCause(err error) bool {
	return errors.Is(err, unix.EBUSY) || errors.Is(err, unix.EAGAIN) || errors.Is(err, unix.ETXTBSY)
}

// protectedLegacyNameAdmits is protectedNameAdmits for an applications@2
// descriptor, which names its program instead of holding it.
func (d *applicationDirectory) protectedLegacyNameAdmits(ctx context.Context, program, name string) error {
	if !protectedName(name) {
		return nil
	}
	if decided, err := placementDecides(program, name); decided {
		return err
	}
	return d.protectedNameWaits(ctx, program, name, func(ctx context.Context) error { return d.programTrust(ctx, program) })
}

// knownTrustedBefore vouches for nothing here: OA's store lies in the
// person's home, so its pin is a cache that needs a second vouch, and the
// trust check reads that vouch itself.
func knownTrustedBefore(context.Context, *oasetup.HeldApplicationManifest, applicationV3ManifestFile) bool {
	return false
}
