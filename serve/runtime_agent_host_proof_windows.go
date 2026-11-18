//go:build windows

package main

import (
	"context"
	"log/slog"

	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
)

// proveAgentHost reports whether the image at path carries host's declared
// signer, by the proof the catalogue host record needs.
func proveAgentHost(ctx context.Context, path string, host *registrationwire.AgentHost) bool {
	if host == nil || host.Signer == "" {
		return false
	}
	held, _, err := holdDeclaredVendor(ctx, path, host.Signer)
	if err != nil {
		slog.Info("applications: the moved agent host's image is not proven; it asks for its right to answer", "host", path, "error", err)
		return false
	}
	_ = held.Close()
	return true
}
