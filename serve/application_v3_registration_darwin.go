//go:build darwin && cgo

package main

import "github.com/openabstractions/abstractions/serve/internal/oasetup"

func applicationV3HeldKey(h *oasetup.HeldApplicationManifest) string {
	if h == nil {
		return ""
	}
	return h.Key
}

func applicationV3HeldProgram(h *oasetup.HeldApplicationManifest) string {
	if h == nil {
		return ""
	}
	return h.Program
}
