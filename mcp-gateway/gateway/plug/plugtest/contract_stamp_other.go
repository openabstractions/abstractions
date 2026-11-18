//go:build !windows && !linux

package plugtest

import (
	"errors"
	"runtime"
)

// StampManifests: on macOS OpenAbstractions reads the application manifest
// from a signed bundle's sealed resource, and plugtest builds no bundle.
func StampManifests(string, []byte, []byte) error {
	return errors.New("plugtest: no manifest stamping on " + runtime.GOOS + ": the plug needs a signed bundle with a sealed manifest")
}
