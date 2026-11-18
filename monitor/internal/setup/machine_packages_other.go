//go:build !windows

package setup

import "errors"

var machineOwnedPackage = func(HeldProgram) error {
	return errors.New("integration packages install into Program Files, on Windows only")
}
