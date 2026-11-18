//go:build windows

package setup

import "fmt"

func msiResult(code uintptr, doing string) error {
	switch code {
	case msiSuccess, msiSuccessRebootRequired:
		return nil
	case msiInstallAlreadyRunning:
		return fmt.Errorf("%w (Windows Installer code %d)", ErrFixupInstallerBusy, code)
	default:
		return fmt.Errorf("Windows Installer could not %s (Windows Installer code %d)", doing, code)
	}
}
