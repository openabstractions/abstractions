//go:build linux

package main

import "context"

// registryHeldImageSHA256 is the held image's SHA-256, read through the held
// descriptor between two Rechecks.
func registryHeldImageSHA256(ctx context.Context, held *heldApplicationManifest) (string, error) {
	hash, _, err := applicationHeldPin(ctx, held)
	return hash, err
}
