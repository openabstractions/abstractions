//go:build !windows

package main

import (
	"context"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
)

func validateRetainedMachineCoreImage(context.Context, *oasetup.HeldApplicationManifest, string) error {
	return errors.New("core install: Windows Installer evidence unavailable")
}
