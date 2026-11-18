//go:build !windows

package main

import (
	"context"
	"errors"
)

func validateRetainedMachineCoreImage(context.Context, *heldApplicationManifest, string) error {
	return errors.New("core install: Windows Installer evidence unavailable")
}
