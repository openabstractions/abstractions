package product

import "maps"

// EngineInstaller describes an engine's own setup package. It does not
// authorize downloads, installation, or provider registration.
type EngineInstaller struct {
	Title, Program, Download, MinCore string
	// Upgrade is the package's UpgradeCode. Offers is true when the package
	// places its models.json (rulings AI and AK).
	Upgrade string
	Offers  bool
}

// EngineInstallerOf gives the installer named by a Setup engine choice.
func EngineInstallerOf(choice string) (EngineInstaller, bool) {
	installer, ok := engineInstallers[choice]
	return installer, ok
}

// EngineInstallers returns the published installer roster by Setup choice.
func EngineInstallers() map[string]EngineInstaller {
	return maps.Clone(engineInstallers)
}

// EngineInstallerSentence is the Catalog's instruction for a missing engine.
func EngineInstallerSentence(title string) string {
	return "Install " + title + " for OpenAbstractions from its own installer."
}
