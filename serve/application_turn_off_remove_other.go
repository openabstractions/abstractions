//go:build !windows

package main

import "github.com/openabstractions/abstractions/serve/internal/oasetup"

import "context"

// runConnectionRemove is not built on this platform; the held image closes.
func runConnectionRemove(_ context.Context, image oasetup.OwnedApplicationImage, _ ownedApplicationBinding, _ []string) error {
	if image.Close != nil {
		_ = image.Close()
	}
	return errConnectionRemoveUnsupported
}
