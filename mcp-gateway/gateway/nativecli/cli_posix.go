//go:build darwin || linux

package nativecli

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/hostprogram"
)

// ClaudeCLI holds the selected native Claude Code program.
type ClaudeCLI struct{ *hostprogram.NativeCLI }

func (c *ClaudeCLI) Check(ctx context.Context) error {
	if c == nil {
		return errors.New("Code selection unavailable")
	}
	return c.CheckProduct(ctx, "Claude Code")
}

func (c *ClaudeCLI) Close() error {
	if c == nil {
		return nil
	}
	return c.Release()
}

func SelectClaudeCLI(ctx context.Context, probe func(context.Context, string) ([]byte, error)) (*ClaudeCLI, error) {
	selected, err := hostprogram.SelectNative(ctx, "Claude Code", "claude", hostprogram.Candidates("claude", hostprogram.Home(), os.Getenv("PATH")), claudeVersionLine, probe)
	if err != nil {
		return nil, err
	}
	return &ClaudeCLI{selected}, nil
}

func SelectClaudeSavedCLI(ctx context.Context, stored []string, probe func(context.Context, string) ([]byte, error)) (*ClaudeCLI, error) {
	if probe == nil {
		return nil, errors.New("saved Code command unavailable")
	}
	selected, err := HoldClaudeSavedCLI(ctx, stored)
	if err != nil {
		return nil, err
	}
	if err := hostprogram.CheckVersion(ctx, selected.NativeCLI, "Claude Code", claudeVersionLine, probe); err != nil {
		return nil, errors.Join(err, selected.Close())
	}
	// A followed version file is named by its version.
	if _, ok := claudePOSIXInstallRoot(selected.Program()); ok && filepath.Base(selected.Program()) != selected.Version() {
		return nil, errors.Join(errors.New("Code version differs from its version file"), selected.Close())
	}
	return selected, nil
}

func HoldClaudeSavedCLI(ctx context.Context, stored []string) (*ClaudeCLI, error) {
	held, err := hostprogram.HoldSaved(ctx, stored, FollowClaudeCLI)
	if err != nil {
		return nil, err
	}
	return &ClaudeCLI{held}, nil
}

// OpenClaudeCode: macOS cold start (A7) and Linux have no launcher here yet.
// A message to a closed Claude waits in its inbox.
func OpenClaudeCode(context.Context) error {
	return errors.New("opening Claude Code is unavailable on this system; open it yourself")
}

// ClaudeRunning reads no process inventory here; callers treat the error as a
// possibly open conversation.
func ClaudeRunning(context.Context) (bool, error) {
	return false, errors.New("Claude process detection is unavailable on this system")
}

// CodexCLI holds the selected native Codex program.
type CodexCLI struct{ *hostprogram.NativeCLI }

func (c *CodexCLI) Check(ctx context.Context) error {
	if c == nil {
		return errors.New("Codex selection unavailable")
	}
	return c.CheckProduct(ctx, "Codex CLI")
}

func (c *CodexCLI) Close() error {
	if c == nil {
		return nil
	}
	return c.Release()
}

func SelectCodexCLI(ctx context.Context, probe func(context.Context, string) ([]byte, error)) (*CodexCLI, error) {
	selected, err := hostprogram.SelectNative(ctx, "Codex CLI", "codex", hostprogram.Candidates("codex", hostprogram.Home(), os.Getenv("PATH")), codexVersionLine, probe)
	if err != nil {
		return nil, err
	}
	return &CodexCLI{selected}, nil
}

func SelectCodexSavedCLI(ctx context.Context, stored []string, probe func(context.Context, string) ([]byte, error)) (*CodexCLI, error) {
	if probe == nil {
		return nil, errors.New("saved Codex command unavailable")
	}
	selected, err := HoldCodexSavedCLI(ctx, stored)
	if err != nil {
		return nil, err
	}
	if err := hostprogram.CheckVersion(ctx, selected.NativeCLI, "Codex CLI", codexVersionLine, probe); err != nil {
		return nil, errors.Join(err, selected.Close())
	}
	return selected, nil
}

func HoldCodexSavedCLI(ctx context.Context, stored []string) (*CodexCLI, error) {
	held, err := hostprogram.HoldSaved(ctx, stored, FollowCodexCLI)
	if err != nil {
		return nil, err
	}
	return &CodexCLI{held}, nil
}

// CodexDesktopRunning: Codex Desktop's registered package exists only on
// Windows.
func CodexDesktopRunning(context.Context) (bool, error) {
	return false, errors.New("Codex Desktop detection is unavailable on this system")
}

// FollowCodexCLI returns the path unchanged: Codex's native command keeps its
// path across updates here.
func FollowCodexCLI(_ context.Context, program string) (string, error) { return program, nil }
