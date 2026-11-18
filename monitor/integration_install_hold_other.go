//go:build !windows

package main

import (
	"context"
	"errors"
)

// holdInstalledHostFiles: an installed integration declares its host under
// the Windows local application data only.
func holdInstalledHostFiles(context.Context, string, string) (func() error, error) {
	return nil, errors.New("an installed integration's host is held on Windows only")
}
