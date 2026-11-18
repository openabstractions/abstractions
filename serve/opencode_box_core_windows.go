//go:build windows

package main

import "github.com/openabstractions/abstraction-provider-kit/go/box"

// The preview widenings equal the box adopters/opencode/connector/
// panel-manifest.json declares; an unsigned runtime uses them until step 10
// (ruling 2026-11-30 proofs-and-sources 4.1). The machine root entry keeps
// the signed core's compiled app (item 4.4).
func init() {
	machineRootWideningApps = append(machineRootWideningApps, openCodeBoxApplication)
	previewBoxes[openCodeBoxApplication] = []box.Widening{
		{Kind: box.AncestorAttributes, Reason: "The app resolves its folder by reading the attributes of every folder above it " +
			"(https://github.com/anomalyco/opencode/issues/53508, fix https://github.com/anomalyco/opencode/pull/53509)"},
		{Kind: box.WriteAttributes, Reason: "Bun 1.3.14 opens every module it imports with FILE_WRITE_ATTRIBUTES " +
			"(https://github.com/oven-sh/bun/issues/44626)"},
	}
}
