package product

import (
	"path/filepath"
	"runtime"
	"slices"

	"github.com/openabstractions/abstraction-storage/go/layout"
)

// coreToolPrograms are the programs the core installer places in the tools
// folder (installer/abstraction.wxs); TestCoreToolProgramsMatchInstaller
// keeps the two equal.
var coreToolPrograms = []string{
	"Abstraction Panel.exe",
	"OpenAbstractions Presenter.exe",
	"inventoryd.exe",
	"modelhostd.exe",
	"modelpack.exe",
	"openabstractions-mcp.exe",
	"openabstractions-system.exe",
	"openabstractions.exe",
	"openabstractionsw.exe",
	"residencyd.exe",
}

// CoreToolPrograms are the file names of every program the core installer
// places in the per-machine tools folder.
func CoreToolPrograms() []string { return slices.Clone(coreToolPrograms) }

// IntegrationsFolder is the per-machine folder that holds each integration's
// programs in a subfolder named after its helper,
// <root>\integrations\<helper>: on Windows under the ProgramFiles known
// folder, "" when it cannot be read; "" on Linux, where integrations install
// per user; "" on macOS until its developer-machine signal is read.
func IntegrationsFolder() string {
	if runtime.GOOS != "windows" {
		return ""
	}
	if dir, err := layout.ProgramFiles(); err == nil {
		return filepath.Join(dir, "OpenAbstractions", "integrations")
	}
	return ""
}

// UserIntegrationsFolder is the person's own folder of installed
// integrations, one subfolder per helper: on Windows
// %LOCALAPPDATA%\Programs\OpenAbstractions\integrations, on Linux
// $HOME/.local/lib/openabstractions/integrations, "" on macOS and when the
// folder's base cannot be read.
func UserIntegrationsFolder() string {
	root, err := layout.AccountInstallRoot()
	if err != nil {
		return ""
	}
	return filepath.Join(root, "integrations")
}
