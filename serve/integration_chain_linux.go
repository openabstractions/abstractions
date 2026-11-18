//go:build linux

package main

import "github.com/openabstractions/abstractions/serve/internal/oasetup"

import "github.com/openabstractions/abstraction-identity/go/privatedir"

// heldIntegrationChain refuses an integration image another account may
// change: the held file, or a folder above it, writable by another account
// (privatedir.CheckHeldChain).
func heldIntegrationChain(h *oasetup.HeldApplicationManifest) error {
	h.Mu.Lock()
	defer h.Mu.Unlock()
	return privatedir.CheckHeldChain(h.File, h.Program)
}
