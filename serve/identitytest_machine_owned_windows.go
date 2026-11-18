//go:build oa_identitytest && windows

package main

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/openabstractions/abstractions/serve/internal/oasetup"
)

// In a runtime built with oa_identitytest, OA_IDENTITYTEST_MACHINE_OWNED
// names one folder whose programs pass the machine-owners placement check,
// and whose held programs share deletion as in a machine-owned folder.
// A test that starts such a runtime as its own child sets it.
func init() {
	dir := os.Getenv("OA_IDENTITYTEST_MACHINE_OWNED")
	if !filepath.IsAbs(dir) {
		return
	}
	root := strings.ToLower(filepath.Clean(dir)) + string(filepath.Separator)
	saved := machinePlacementCheck
	machinePlacementCheck = func(program string) error {
		if strings.HasPrefix(strings.ToLower(filepath.Clean(program)), root) {
			return nil
		}
		return saved(program)
	}
	savedHeld := oasetup.HeldImageMachineOwned
	oasetup.HeldImageMachineOwned = func(held *os.File, path string) error {
		if strings.HasPrefix(strings.ToLower(filepath.Clean(path)), root) {
			return nil
		}
		return savedHeld(held, path)
	}
}
