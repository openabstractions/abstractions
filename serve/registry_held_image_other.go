//go:build !windows && !linux

package main

import "context"

func registryHeldImageSHA256(context.Context, *heldApplicationManifest) (string, error) {
	return "", errApplicationManifestUnsupported
}
