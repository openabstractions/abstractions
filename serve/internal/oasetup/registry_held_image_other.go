//go:build !windows && !linux

package oasetup

import "context"

func RegistryHeldImageSHA256(context.Context, *HeldApplicationManifest) (string, error) {
	return "", ErrApplicationManifestUnsupported
}
