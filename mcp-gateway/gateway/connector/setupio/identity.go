package setupio

// The host-neutral identity checks live in the public gateway/setupio; these
// names forward to it until the agent functions below move to their adapters.

import (
	"errors"
	"github.com/openabstractions/abstraction-storage/go/layout"
	public "github.com/openabstractions/abstractions/mcp-gateway/gateway/setupio"
	"os"
	"path/filepath"
)

type IdentityRef = public.IdentityRef

var (
	Open         = public.Open
	Describe     = public.Describe
	Current      = public.Current
	ConfigObject = public.ConfigObject
)

func ClaudeHome() (string, error) {
	return ClaudeHomeFor(layout.Current(), os.Getenv("CLAUDE_CONFIG_DIR"), layout.ProcessHome)
}
func ClaudeHomeFor(platform layout.Platform, override string, home func() (string, error)) (string, error) {
	if _, err := layout.Resolve(platform); err != nil {
		return "", err
	}
	if root := override; root != "" {
		if !filepath.IsAbs(root) {
			return "", errors.New("Claude settings directory must be absolute")
		}
		return root, nil
	}
	return home()
}

// ClaudeConfigDir is Claude Code's configuration folder: the absolute
// CLAUDE_CONFIG_DIR override, else .claude in the home folder.
func ClaudeConfigDir() (string, error) {
	return ClaudeConfigDirFor(layout.Current(), os.Getenv("CLAUDE_CONFIG_DIR"), layout.ProcessHome)
}
func ClaudeConfigDirFor(platform layout.Platform, override string, home func() (string, error)) (string, error) {
	root, err := ClaudeHomeFor(platform, override, home)
	if err != nil || override != "" {
		return root, err
	}
	return filepath.Join(root, ".claude"), nil
}
