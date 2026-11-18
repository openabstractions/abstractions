package setupio

// The host-neutral identity checks live in the public gateway/setupio; these
// names forward to it until the agent functions below move to their adapters.

import (
	"context"
	"errors"
	"github.com/openabstractions/abstraction-facade/go/runtime/packaged"
	"github.com/openabstractions/abstraction-storage/go/layout"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/nativecli"
	public "github.com/openabstractions/abstractions/mcp-gateway/gateway/setupio"
	"os"
	"path/filepath"
	"runtime"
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
func CodexCLIIdentity(ctx context.Context, program string) (IdentityRef, string, error) {
	if runtime.GOOS != "windows" {
		return Open(ctx, program, false)
	}
	// A saved Codex Desktop path names a package version its update removed;
	// it follows to the registered version, which the match below verifies.
	program, err := nativecli.FollowCodexCLI(ctx, program)
	if err != nil {
		return nil, "", err
	}
	image, matched, err := packaged.MatchImage(ctx, "OpenAI.Codex_2p2nqsd0c76g0", "app/resources/codex.exe", program)
	if err != nil {
		return nil, "", err
	}
	if !matched {
		return Open(ctx, program, false)
	}
	stored, err := Describe(image, false)
	if err == nil {
		err = image.Check(ctx)
	}
	if err != nil {
		return nil, "", errors.Join(err, image.Close())
	}
	return image, stored, nil
}
