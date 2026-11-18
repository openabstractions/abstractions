//go:build !windows

package main

import "context"

// runConnectionRemove is not built on this platform; the held image closes.
func runConnectionRemove(_ context.Context, image ownedApplicationImage, _ ownedApplicationBinding, _ []string) error {
	if image.close != nil {
		_ = image.close()
	}
	return errConnectionRemoveUnsupported
}
