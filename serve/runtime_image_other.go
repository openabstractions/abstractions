//go:build !windows

package main

import "os"

// ownRuntimeImageWatch: the installed supervisor and its image check are
// Windows-only (SUPERVISION.md).
func ownRuntimeImageWatch() (runtimeImageWatch, bool) { return runtimeImageWatch{}, false }

func readRuntimeSigner() (string, bool) { return "", false }

func currentImageName() (string, error) { return os.Executable() }
