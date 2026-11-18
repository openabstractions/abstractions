//go:build !windows

package main

import "github.com/openabstractions/abstractions/serve/internal/oasetup"

// Only Windows pins unsigned images; elsewhere no image is refused by stamp.
func applicationHeldStamp(*oasetup.HeldApplicationManifest) string { return "" }
