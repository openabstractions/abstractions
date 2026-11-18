//go:build windows

package knownfolders

import "github.com/openabstractions/abstraction-storage/go/layout"

// pinnedFolders are the known folders under the profile that OA reads,
// besides the local application data folder layout.LocalAppData reads.
var pinnedFolders = []string{"RoamingAppData", "Desktop", "Documents", "Downloads", "Pictures"}

// pinKnownFolders makes this process's first known-folder lookups now, under
// the stand-in. Windows keeps a process's first answer, so a test that moves
// the folders later with Under leaves every known folder at the stand-in
// instead of fixing it at that test's own folder for the tests after it.
func pinKnownFolders() {
	_, _ = layout.LocalAppData()
	known := layout.Current().Known
	for _, name := range pinnedFolders {
		_, _ = known(name)
	}
}
