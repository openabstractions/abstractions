package product

import (
	"slices"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/plug"
)

// coreToolPrograms are the programs the core installer places in the tools
// folder (installer/abstraction.wxs); TestCoreToolProgramsMatchInstaller
// keeps the two equal.
var coreToolPrograms = []string{
	"Abstraction Panel.exe",
	"OpenAbstractions Presenter.exe",
	"inventoryd.exe",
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

// IntegrationsFolder is the per-machine folder of installed integrations
// (plug.IntegrationsFolder).
func IntegrationsFolder() string { return plug.IntegrationsFolder() }

// UserIntegrationsFolder is the person's own folder of installed
// integrations (plug.UserIntegrationsFolder).
func UserIntegrationsFolder() string { return plug.UserIntegrationsFolder() }
