//go:build windows

package setup

import (
	"fmt"

	"golang.org/x/sys/windows"
)

// Windows Installer calls the per-user desktop integration package uses
// (desktop_integration_windows.go).
var (
	installProduct = msi.NewProc("MsiInstallProductW")
	enableLog      = msi.NewProc("MsiEnableLogW")
)

// installLogFlushEach is MsiEnableLog's attribute that flushes one line at
// a time.
const installLogFlushEach = 0x2

func decodeMSIText(raw []byte, unicode bool) string {
	if unicode {
		units := make([]uint16, 0, len(raw)/2)
		for i := 0; i+1 < len(raw); i += 2 {
			units = append(units, uint16(raw[i])|uint16(raw[i+1])<<8)
		}
		return windows.UTF16ToString(units)
	}
	return string(raw)
}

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
