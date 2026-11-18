//go:build linux || darwin

package userpackage

import (
	"os"
	"testing"

	"github.com/openabstractions/abstraction-identity/testisolation/personfolders"
)

// TestMain keeps every test's per-user folders in a temporary stand-in.
func TestMain(m *testing.M) { os.Exit(personfolders.Main(m)) }
