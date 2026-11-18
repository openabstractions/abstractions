//go:build !linux

package main

// heldIntegrationChain checks nothing here: the image's folder trust is
// read by the system's own signature and folder rules.
func heldIntegrationChain(*heldApplicationManifest) error { return nil }
