//go:build !windows && !linux && (!darwin || !cgo)

package main

import "github.com/openabstractions/abstractions/serve/internal/oasetup"

func applicationV3HeldKey(*oasetup.HeldApplicationManifest) string { return "" }

func applicationV3HeldProgram(*oasetup.HeldApplicationManifest) string { return "" }
