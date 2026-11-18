package plug

import (
	identity "github.com/openabstractions/abstraction-identity"
	"path/filepath"
	"runtime"

	"github.com/openabstractions/abstraction-storage/go/layout"
)

// OwnFolders are the folders OpenAbstractions installs its own programs in:
// the machine-wide folder, the per-user folder of 0.9.0 and its previews,
// and the per-user helper copies those releases kept. An entry in an app's
// settings that starts a program outside them is the person's.
func OwnFolders() []string {
	var folders []string
	if runtime.GOOS == "linux" {
		// A preview's root install.
		folders = append(folders, "/opt/openabstractions")
	}
	if runtime.GOOS != "windows" {
		// The package's folder in the home.
		if root, err := layout.AccountInstallRoot(); err == nil {
			folders = append(folders, root)
		}
	}
	if dir, err := layout.ProgramFiles(); err == nil && dir != "" {
		folders = append(folders, filepath.Join(dir, "OpenAbstractions"))
	}
	if dir, err := layout.LocalAppData(); err == nil && dir != "" {
		folders = append(folders, filepath.Join(dir, "Programs", "OpenAbstractions"))
	}
	if dir, err := layout.AccountLocalAppData(); err == nil && dir != "" {
		folders = append(folders, filepath.Join(dir, "Programs", "OpenAbstractions"))
	}
	if dir, err := layout.SetupConfig(); err == nil && dir != "" {
		folders = append(folders, filepath.Join(dir, "agent-integrations"))
	}
	return folders
}

// InFolders reports whether the absolute program path lies inside one of
// folders: by file identity when the folder exists, and by name when it
// cannot be read, so an entry whose files are gone is still recognised.
func InFolders(program string, folders []string) bool {
	if program == "" || !filepath.IsAbs(program) {
		return false
	}
	for _, folder := range folders {
		if folder == "" || !filepath.IsAbs(folder) {
			continue
		}
		inside, err := identity.Within(program, folder)
		if err != nil {
			inside = identity.PathNameWithin(filepath.Clean(program), filepath.Clean(folder))
		}
		if inside {
			return true
		}
	}
	return false
}
