package main

// hostUpgradeGuard refuses a host launch with exit status 1 (exitUpgradeInProgress) while an installer
// replaces this installation.
func hostUpgradeGuard() error { return refuseDuringUpgrade() }
