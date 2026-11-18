//go:build linux

package oasetup

import "context"

// RegistryHeldImageSHA256 is the held image's SHA-256, read through the held
// descriptor between two Rechecks.
func RegistryHeldImageSHA256(ctx context.Context, held *HeldApplicationManifest) (string, error) {
	hash, _, err := ApplicationHeldPin(ctx, held)
	return hash, err
}
