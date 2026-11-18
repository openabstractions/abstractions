package setup

import (
	"errors"
	"regexp"
)

// ErrFixupInstallerBusy is Windows Installer running another installation.
var ErrFixupInstallerBusy = errors.New("another installation is running")

var (
	fixupUpgradeCode = regexp.MustCompile(`^\{[0-9A-F]{8}-[0-9A-F]{4}-[0-9A-F]{4}-[0-9A-F]{4}-[0-9A-F]{12}\}$`)
	fixupVersion     = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)
)
