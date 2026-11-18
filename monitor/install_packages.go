//go:build windows

package main

import (
	"context"
	"log/slog"
	"path/filepath"

	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// runInstallPackages is --install-packages <stage>: the elevated side of the
// one administrator question for machine packages. It refuses to run
// unelevated or with a relative stage.
func runInstallPackages(stage string) int {
	defer startPanelLogging("install-packages").Stop()
	if elevated, err := processElevated(); err != nil || !elevated || !filepath.IsAbs(stage) {
		slog.Warn("install packages refused: not elevated or no full stage path", "component", "setup")
		return 2
	}
	ctx := context.Background()
	// The apps' declared programs: a package whose app is open waits.
	hosts := setupDeclaredCatalog(ctx, setup.NewCatalog())
	if err := setup.InstallStagedMachinePackages(ctx, stage, hosts); err != nil {
		slog.Warn("install packages: {cause}", "component", "setup", "cause", err)
		return 1
	}
	return 0
}
