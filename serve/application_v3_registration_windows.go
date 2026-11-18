//go:build windows

package main

import "github.com/openabstractions/abstractions/serve/internal/oasetup"

func applicationV3HeldKey(held *oasetup.HeldApplicationManifest) string { return held.Key }

func applicationV3HeldProgram(held *oasetup.HeldApplicationManifest) string { return held.Program }
