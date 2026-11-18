//go:build !windows

package main

import (
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
)

// systemd and launchd run `openabstractions serve runtime` directly with their
// own restart policy; the host is the Windows lifetime owner.
func serveHost([]string) error {
	return &oasetup.ExitError{Code: oasetup.ExitUsage, Err: errors.New("serve supervisor is the Windows runtime supervisor; on this platform the installed service manager runs serve runtime directly")}
}

// installedSupervisorClaim is empty: the service manager is the one
// supervisor here.
func installedSupervisorClaim() (string, error) { return "", nil }
