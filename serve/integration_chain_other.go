//go:build !linux

package main

import "github.com/openabstractions/abstractions/serve/internal/oasetup"

// heldIntegrationChain checks nothing here: the image's folder trust is
// read by the system's own signature and folder rules.
func heldIntegrationChain(*oasetup.HeldApplicationManifest) error { return nil }
