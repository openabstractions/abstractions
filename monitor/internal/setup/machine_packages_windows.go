package setup

import (
	identity "github.com/openabstractions/abstraction-identity"
	"golang.org/x/sys/windows"
)

// machineOwnedPackage reports, through the held handle, whether the package
// lies in OpenAbstractions' install folder in a folder only administrators
// change.
var machineOwnedPackage = func(held HeldProgram) error {
	return identity.InstallFolderImage(windows.Handle(held.file.Fd()))
}
