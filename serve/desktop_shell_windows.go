package main

import (
	"os"
	"path/filepath"

	identity "github.com/openabstractions/abstraction-identity"
)

// desktopShell reports the program that starts what the person opens from
// the desktop: Explorer in the Windows folder.
func desktopShell(path string) bool {
	root := os.Getenv("SystemRoot")
	return root != "" && identity.SamePathName(path, filepath.Join(root, "explorer.exe"))
}
