//go:build !windows

package oasetup

import (
	"errors"
	"os"
)

// HeldImageMachineOwned refuses: a package here replaces a running helper's
// file at its name, and the earlier file has no name left to prove. The
// moved helper is not admitted. Tests replace it.
var HeldImageMachineOwned = func(*os.File, string) error {
	return errors.New("no folder proof for an earlier helper's file on this system")
}
