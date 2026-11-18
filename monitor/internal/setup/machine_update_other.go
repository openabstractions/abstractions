//go:build !windows

package setup

import (
	"context"
	"errors"
)

func runElevatedPackageInstall(context.Context, string) error {
	return errors.New("packages for every account install on Windows only")
}
