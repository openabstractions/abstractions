package main

import (
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
)

// Windows Installer cannot overwrite an executable while any process runs it.
// It moves that image to Config.Msi instead and requires a restart to delete
// it. Begin-upgrade stops the installation's processes, but an activation can
// load tools\openabstractions.exe again before InstallFiles reaches it: an SDK
// client outside the folder runs `openabstractions.exe start`, which the
// exclusion refuses only after Windows has mapped the image (owner's PC,
// 2026-11-07, R6 to R7: tools\openabstractions.exe "is being held in use"
// 0.6 s after the stop, and the upgrade required a restart).
//
// A running image can still be renamed within its volume. The core MSI
// moves the proved previous programs under the v2 record in the one shared
// tools folder. Mapped DLLs keep the separate v1 record and directory. Burn's
// early begin-upgrade moves neither because it may never run the core MSI.

func finishUpgradeAsideDir(folder, dir string) []string {
	return oasetup.SettleUpgradeAsideDir(folder, dir, nil, nil, false, false)
}
