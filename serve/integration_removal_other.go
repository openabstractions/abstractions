//go:build !windows

package main

import "context"

// integrationRemovalCheck reports that a missing integration folder is an
// uninstall outside Windows.
func integrationRemovalCheck(context.Context) integrationRemovalDecision {
	return integrationRemovalDecision{remove: true}
}
