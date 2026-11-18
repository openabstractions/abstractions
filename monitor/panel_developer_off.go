//go:build !paneldev

package main

import "github.com/openabstractions/abstractions/monitor/internal/setup"

// panelDeveloperAvailable reports that this build has no developer page.
const panelDeveloperAvailable = false

func runDeveloperPanel(*panelRun, string, bool, bool, applicationStart, *setup.PublicTransfer) error {
	return errPanelDeveloperUnavailable
}
