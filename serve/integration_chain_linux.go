//go:build linux

package main

import "github.com/openabstractions/abstraction-identity/go/privatedir"

// heldIntegrationChain refuses an integration image another account may
// change: the held file, or a folder above it, writable by another account
// (privatedir.CheckHeldChain).
func heldIntegrationChain(h *heldApplicationManifest) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	return privatedir.CheckHeldChain(h.file, h.program)
}
