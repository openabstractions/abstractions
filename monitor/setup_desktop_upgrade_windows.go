//go:build windows

package main

import (
	"context"
	"log/slog"
	"regexp"
	"time"

	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

const (
	desktopUpgradeSettled = 0
	desktopUpgradeRefused = 22
)

// desktopIntegrationTimeout bounds one maintenance run of the installed
// integrations.
const desktopIntegrationTimeout = 12 * time.Minute

const desktopUpgradeClaim = "Local\\OpenAbstractions.SetupDesktopIntegration"

func claimDesktopUpgrade() (func(), bool, error) { return claimNamed(desktopUpgradeClaim) }

// installerFinishChain is the bundle's Finish nonce on
// --maintain-desktop-integration (installer/apps/bundle-actions).
var installerFinishChain = regexp.MustCompile(`^[a-f0-9]{32}$`)

// runInstallerDesktopUpgrade is the bundle's maintenance verb: after a core
// upgrade it keeps every installed integration working (maintainIntegrations).
// Each app's own installer maintains that app's desktop integration.
// Its records, and the integration update records the Apps rows read, go
// to OpenAbstractions' log.
func runInstallerDesktopUpgrade(_ bool, chain string) int {
	defer startPanelLogging("maintain").Stop()
	if elevated, err := processElevated(); err != nil || elevated {
		slog.Warn("maintain integrations refused: the pass runs as the person, unelevated", "component", "setup", "cause", err)
		return desktopUpgradeRefused
	}
	if chain != "" && !installerFinishChain.MatchString(chain) {
		slog.Warn("maintain integrations refused: the Finish chain is malformed", "component", "setup")
		return desktopUpgradeRefused
	}
	home, err := setup.CurrentHome()
	if err != nil || home.Isolated {
		slog.Warn("maintain integrations refused: no account home, or an isolated one", "component", "setup", "cause", err)
		return desktopUpgradeRefused
	}
	ctx, cancel := context.WithTimeout(context.Background(), desktopIntegrationTimeout)
	defer cancel()
	release, acquired, err := claimDesktopUpgrade()
	if err != nil || !acquired {
		slog.Info("maintain integrations: another pass runs", "component", "setup", "cause", err)
		return desktopUpgradeRefused
	}
	defer release()
	p := new(servicePanel)
	journal, err := p.setupJournalForPanel()
	if err != nil {
		slog.Warn("maintain integrations: {cause}", "component", "setup", "cause", err)
		return desktopUpgradeRefused
	}
	p.maintainIntegrations(ctx, setupDeclaredCatalog(ctx, journal.Catalog()))
	if chain != "" {
		slog.Info("Finish chain {chain}: no app integration is maintained by the core", "component", "setup", "chain", chain)
	}
	return desktopUpgradeSettled
}
