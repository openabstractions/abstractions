//go:build darwin || linux

package nativecli

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/hostprogram"
)

// nativeFixture copies this test program, a native executable, to path.
func nativeFixture(t *testing.T, path string) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	in, err := os.Open(self)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	out, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0700)
	if err != nil {
		t.Fatal(err)
	}
	_, err = io.Copy(out, in)
	if err = errors.Join(err, out.Close()); err != nil {
		t.Fatal(err)
	}
}

func claudeProbe(version string) func(context.Context, string) ([]byte, error) {
	return func(context.Context, string) ([]byte, error) { return []byte(version + " (Claude Code)\n"), nil }
}

// Claude's native installer layout: ~/.local/bin/claude links to
// ~/.local/share/claude/versions/<version>. The selection holds the version
// file, refuses an npm script elsewhere on PATH, and a saved locator follows
// the installer's update to the newest version.
func TestPOSIXClaudeSelectionHoldsTheNativeInstallerVersion(t *testing.T) {
	ctx := context.Background()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	versions := filepath.Join(home, ".local", "share", "claude", "versions")
	nativeFixture(t, filepath.Join(versions, "2.1.1"))
	bin := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(bin, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(versions, "2.1.1"), filepath.Join(bin, "claude")); err != nil {
		t.Fatal(err)
	}
	npm := filepath.Join(home, "npm", "bin")
	if err := os.MkdirAll(npm, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(npm, "claude"), []byte("#!/usr/bin/env node\nrequire('./cli.js')\n"), 0700); err != nil {
		t.Fatal(err)
	}

	selected, err := hostprogram.SelectNative(ctx, "Claude Code", "claude", hostprogram.Candidates("claude", home, npm), claudeVersionLine, claudeProbe("2.1.1"))
	if err != nil {
		t.Fatal(err)
	}
	if selected.Program() != filepath.Join(versions, "2.1.1") || selected.Version() != "2.1.1" {
		t.Fatal("selected", selected.Program(), selected.Version())
	}
	id, err := fileid.Resolve(ctx, fileid.Self, selected.Program(), fileid.Options{Links: fileid.RefuseLinks})
	if err != nil {
		t.Fatal(err)
	}
	stored, err := id.Stored()
	if err != nil {
		t.Fatal(err)
	}
	if err := selected.Release(); err != nil {
		t.Fatal(err)
	}

	// The installer updates: a new version file, the old one removed.
	nativeFixture(t, filepath.Join(versions, "2.1.10"))
	if err := os.Remove(filepath.Join(versions, "2.1.1")); err != nil {
		t.Fatal(err)
	}
	saved, err := SelectClaudeSavedCLI(ctx, []string{stored.String()}, claudeProbe("2.1.10"))
	if err != nil {
		t.Fatal(err)
	}
	defer saved.Close()
	if saved.Program() != filepath.Join(versions, "2.1.10") || saved.Version() != "2.1.10" {
		t.Fatal("followed", saved.Program(), saved.Version())
	}
	if !SameClaudeCLIInstall(stored.Path(), saved.Program()) {
		t.Fatal("two versions of one native installation differ")
	}
	if _, err := SelectClaudeSavedCLI(ctx, []string{stored.String()}, claudeProbe("2.1.9")); err == nil {
		t.Fatal("a version file reporting another version was accepted")
	}
}

func TestPOSIXCLISelectionRefusesScriptsAndAmbiguity(t *testing.T) {
	ctx := context.Background()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	npm := filepath.Join(home, "npm")
	if err := os.MkdirAll(npm, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(npm, "codex"), []byte("#!/usr/bin/env node\n"), 0700); err != nil {
		t.Fatal(err)
	}
	probe := func(context.Context, string) ([]byte, error) { return []byte("codex-cli 0.130.0\n"), nil }
	_, err = hostprogram.SelectNative(ctx, "Codex CLI", "codex", hostprogram.Candidates("codex", home, npm), codexVersionLine, probe)
	if err == nil || !strings.Contains(err.Error(), "Install the native Codex CLI") {
		t.Fatal("npm script selected or unexplained", err)
	}

	first, second := filepath.Join(home, "a"), filepath.Join(home, "b")
	nativeFixture(t, filepath.Join(first, "codex"))
	nativeFixture(t, filepath.Join(second, "codex"))
	_, err = hostprogram.SelectNative(ctx, "Codex CLI", "codex", hostprogram.Candidates("codex", home, first+string(os.PathListSeparator)+second), codexVersionLine, probe)
	if err == nil || !strings.Contains(err.Error(), "Several") {
		t.Fatal("two different native programs selected", err)
	}

	// One program reached twice through a link is one choice.
	if err := os.Remove(filepath.Join(second, "codex")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(first, "codex"), filepath.Join(second, "codex")); err != nil {
		t.Fatal(err)
	}
	selected, err := hostprogram.SelectNative(ctx, "Codex CLI", "codex", hostprogram.Candidates("codex", home, first+string(os.PathListSeparator)+second), codexVersionLine, probe)
	if err != nil {
		t.Fatal(err)
	}
	defer selected.Release()
	if selected.Version() != "0.130.0" || selected.Program() != filepath.Join(first, "codex") {
		t.Fatal(selected.Program(), selected.Version())
	}
	bad := func(context.Context, string) ([]byte, error) { return []byte("not codex\n"), nil }
	if _, err := hostprogram.SelectNative(ctx, "Codex CLI", "codex", []string{filepath.Join(first, "codex")}, codexVersionLine, bad); err == nil {
		t.Fatal("a program without the vendor's version line was selected")
	}
}
