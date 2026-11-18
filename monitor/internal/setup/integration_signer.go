package setup

import (
	"errors"
	"fmt"
	"log/slog"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations/releases"
)

// installedPackageSigner reads the trusted publisher of the package Windows
// Installer cached for the installed copy of upgradeCode; ok is false for an
// unsigned or unread one. Tests replace it.
var installedPackageSigner = func(upgradeCode string) (subject string, ok bool) {
	path, err := releases.InstalledPackageFile(upgradeCode)
	if err != nil || path == "" {
		slog.Warn("the publisher of installed package {upgrade} could not be read: {cause}", "component", "setup", "upgrade", upgradeCode, "cause", errors.Join(err, errors.New("Windows Installer holds no cached package")))
		return "", false
	}
	return installedCopySigner(path)
}

// updateSignerAdmits checks the package at path against the installed copy
// it replaces: a signed installed copy admits only a package of the same
// publisher; an unsigned one admits an unsigned package or one signed by
// this program's publisher.
func updateSignerAdmits(p DesktopIntegration, path string) error {
	installed, signed := installedPackageSigner(p.UpgradeCode)
	candidate, candidateSigned := installedCopySigner(path)
	if signed {
		if candidateSigned && candidate == installed {
			return nil
		}
		return fmt.Errorf("%s's package does not come from %s, the publisher of the installed copy", p.Title, installed)
	}
	if !candidateSigned {
		return nil
	}
	if own, ok := runningSigner(); ok && own == candidate {
		return nil
	}
	return errors.New(p.Title + "'s package comes from " + candidate + ", and the installed copy from no publisher OpenAbstractions trusts")
}
