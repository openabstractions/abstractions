//go:build !windows

package setup

import (
	"os"
	"path/filepath"
	"testing"
)

func shortTheNoiseFixturePath(t *testing.T, path string) string {
	t.Helper()
	return path
}

// shortTheNoiseTempRoot is the real folder behind /tmp where the system's
// temporary folder is longer: a macOS TMPDIR under /var/folders leaves no
// room for the engine folder inside TheNoise's 87-character limit, and on
// macOS /tmp is a link to /private/tmp, which Setup refuses on the path.
func shortTheNoiseTempRoot() string {
	short, err := filepath.EvalSymlinks("/tmp")
	if err != nil || len(short) >= len(os.TempDir()) {
		return ""
	}
	return short
}
