//go:build !windows

package runtimehost

import (
	"os"
	"testing"

	"github.com/openabstractions/abstractions/serve/internal/knownfolders"
	"github.com/openabstractions/abstraction-identity/testisolation/personfolders"
)

// TestMain runs this package's tests with the person's per-user folders
// inside a temporary folder (personfolders.Main); on Windows the TestMain
// of host_windows_test.go does.
func TestMain(m *testing.M) { os.Exit(personfolders.Main(knownfolders.Pinned(m))) }
