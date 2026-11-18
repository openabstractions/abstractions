//go:build !linux

package main

import "testing"

// registrableMachineFolder: Windows and macOS register a fixture image from
// a test folder.
func registrableMachineFolder(t *testing.T) string {
	t.Helper()
	return installedPerMachine(t)
}
