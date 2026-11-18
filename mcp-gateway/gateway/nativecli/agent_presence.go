package nativecli

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	"github.com/openabstractions/abstraction-facade/go/runtime/packaged"
)

// AgentProgramPresent is the Panel's read-only display hint. Connection
// setup still selects and verifies its own image.
func AgentProgramPresent(ctx context.Context, party string) bool {
	var family, bundle string
	switch party {
	case "claude":
		family, bundle = "Claude_pzs8sxrjxfjjc", "Claude.app"
	case "codex":
		family, bundle = codexProductFamily, "ChatGPT.app"
	default:
		return false
	}
	if runtime.GOOS == "windows" {
		if rows, err := packaged.Registrations(ctx, family); err == nil && len(rows) > 0 {
			return true
		}
	}
	if runtime.GOOS == "darwin" {
		home, _ := os.UserHomeDir()
		for _, dir := range []string{"/Applications", filepath.Join(home, "Applications")} {
			if !filepath.IsAbs(dir) {
				continue
			}
			if info, err := os.Stat(filepath.Join(dir, bundle)); err == nil && info.IsDir() {
				return true
			}
		}
	}
	_, err := exec.LookPath(party)
	return err == nil
}
