package product

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"slices"
)

// DesktopInstallerDiagnostics describes the diagnostic records owned by a
// shipped desktop installer. Only these records can reach the Panel.
type DesktopInstallerDiagnostics struct {
	Title                string
	Prefix               string
	ProcessAction        string
	Actions              []string
	FailureStages        []string
	ChildStages          []string
	SettingsAction       string
	SettingsConflictExit string
}

// installer_diagnostics.json is each Catalog app's installer diagnostics
// declaration, by app ID. The adopter's installer build writes it from the
// names its own MSI and native actions use (for OpenCode,
// build_installer.setup_diagnostics_declaration).
//
//go:embed installer_diagnostics.json
var desktopDiagnosticsDeclarations []byte

var desktopDiagnostics = func() map[string]DesktopInstallerDiagnostics {
	var declarations map[string]DesktopInstallerDiagnostics
	if err := json.Unmarshal(desktopDiagnosticsDeclarations, &declarations); err != nil {
		panic(fmt.Errorf("decode compiled desktop installer diagnostics: %w", err))
	}
	return declarations
}()

// DesktopInstallerLog selects the declared grammar for an admitted Catalog
// app.
func DesktopInstallerLog(app string) (DesktopInstallerDiagnostics, bool) {
	spec, ok := desktopDiagnostics[app]
	if !ok {
		return DesktopInstallerDiagnostics{}, false
	}
	spec.Title = AgentConnectionTitle(app)
	spec.Actions = slices.Clone(spec.Actions)
	spec.FailureStages = slices.Clone(spec.FailureStages)
	spec.ChildStages = slices.Clone(spec.ChildStages)
	return spec, true
}
