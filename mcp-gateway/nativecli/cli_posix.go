//go:build darwin || linux

package nativecli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"github.com/openabstractions/abstraction-facade/go/programfiles"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
)

// On macOS and Linux OA selects only a vendor's native program: a Mach-O or
// ELF executable for this machine (p-1 ruling, 2026-12-05). An npm install's
// command is a Node script, a shared interpreter, and is never selected.
// Candidates come in this order: ~/.local/bin, where Claude's native
// installer puts its command, then this process's PATH, then Homebrew and
// /usr/local. A command that is a link is resolved, and the file it names is
// held by file key. Two different native programs are ambiguous and refused.

// posixCLI is the held native program of one vendor CLI and its version.
type posixCLI struct {
	mu      sync.Mutex
	image   nativeProductImage
	version string
	closed  bool
}

func (c *posixCLI) Program() string { return c.image.Program() }
func (c *posixCLI) FileKey() string { return c.image.FileKey() }
func (c *posixCLI) Version() string { return c.version }

func (c *posixCLI) check(ctx context.Context, product string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.image == nil {
		return errors.New(product + " selection is closed")
	}
	return c.image.Check(ctx)
}

func (c *posixCLI) close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.image == nil {
		c.closed = true
		return nil
	}
	c.closed = true
	return c.image.Close()
}

// errScriptCommand marks a command that is a script, such as an npm install.
var errScriptCommand = errors.New("the command is a script, not a native program")

// holdNativeCLI resolves program's links and holds the native executable it
// names. It runs nothing.
func holdNativeCLI(ctx context.Context, program string) (nativeProductImage, error) {
	if !filepath.IsAbs(program) {
		return nil, errors.New("native command path must be absolute")
	}
	resolved, err := filepath.EvalSymlinks(program)
	if err != nil {
		return nil, err
	}
	directory, err := programfiles.HoldDirectory(filepath.Dir(resolved))
	if err != nil {
		return nil, err
	}
	held, err := fileid.Open(ctx, fileid.Self, resolved, fileid.Options{Links: fileid.RefuseLinks, Read: true})
	if err != nil {
		return nil, errors.Join(err, directory.Release())
	}
	file := held.File()
	fail := func(err error) (nativeProductImage, error) {
		return nil, errors.Join(err, held.Close(), directory.Release())
	}
	id := held.FileID()
	info, err := file.Stat()
	if err != nil {
		return fail(err)
	}
	if id.IsDir() || id.Links() != 1 || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
		return fail(errors.New("native command must be one ordinary executable file"))
	}
	if err := NativeExecutable(file, info.Size()); err != nil {
		return fail(fmt.Errorf("%w: %s", errScriptCommand, resolved))
	}
	if identity.ScriptHostProgram(id.Path(), identity.Code{}) {
		return fail(fmt.Errorf("%w: %s", errScriptCommand, resolved))
	}
	image := AdoptImage(file, directory, id.Path(), id.Key())
	if err := image.Check(ctx); err != nil {
		return nil, errors.Join(err, image.Close())
	}
	return image, nil
}

// nativeCLICandidates lists where a vendor command named name may be, in the
// ruled order. Relative PATH entries are skipped: they name no fixed place.
func nativeCLICandidates(name, home, searchPath string) []string {
	var dirs []string
	if filepath.IsAbs(home) {
		dirs = append(dirs, filepath.Join(home, ".local", "bin"))
	}
	for _, dir := range filepath.SplitList(searchPath) {
		if filepath.IsAbs(dir) {
			dirs = append(dirs, dir)
		}
	}
	dirs = append(dirs, "/opt/homebrew/bin", "/usr/local/bin")
	seen := map[string]bool{}
	var out []string
	for _, dir := range dirs {
		program := filepath.Join(filepath.Clean(dir), name)
		if !seen[program] && len(out) < 256 {
			seen[program] = true
			out = append(out, program)
		}
	}
	return out
}

// selectNativeCLI holds the one native program the candidates name and
// checks the version line it prints.
func selectNativeCLI(ctx context.Context, product, name string, candidates []string, line *regexp.Regexp, probe func(context.Context, string) ([]byte, error)) (*posixCLI, error) {
	if probe == nil {
		return nil, errors.New(product + " version check is unavailable")
	}
	var selected nativeProductImage
	script := false
	fail := func(err error) (*posixCLI, error) {
		if selected != nil {
			err = errors.Join(err, selected.Close())
		}
		return nil, err
	}
	for _, program := range candidates {
		if err := ctx.Err(); err != nil {
			return fail(err)
		}
		if _, err := os.Lstat(program); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return fail(err)
		}
		image, err := holdNativeCLI(ctx, program)
		if errors.Is(err, errScriptCommand) {
			script = true
			continue
		}
		if errors.Is(err, os.ErrNotExist) {
			continue // a link to a removed version
		}
		if err != nil {
			return fail(err)
		}
		if selected == nil {
			selected = image
			continue
		}
		same := selected.FileKey() == image.FileKey()
		if err := image.Close(); err != nil {
			return fail(err)
		}
		if !same {
			return fail(fmt.Errorf("Several %s programs are installed; keep one and retry", product))
		}
	}
	if selected == nil {
		if script {
			return nil, fmt.Errorf("Install the native %s to connect it.", product)
		}
		return nil, fmt.Errorf("%s is not installed; install it and retry", product)
	}
	result := &posixCLI{image: selected}
	selected = nil
	if err := checkCLIVersion(ctx, result, product, line, probe); err != nil {
		return nil, errors.Join(err, result.close())
	}
	return result, nil
}

func checkCLIVersion(ctx context.Context, c *posixCLI, product string, line *regexp.Regexp, probe func(context.Context, string) ([]byte, error)) error {
	if err := c.check(ctx, product); err != nil {
		return err
	}
	output, err := probe(ctx, c.Program())
	if err != nil {
		return err
	}
	if len(output) > 256 || strings.IndexByte(string(output), 0) >= 0 {
		return errors.New(product + " version response is invalid")
	}
	match := line.FindSubmatch(output)
	if len(match) != 2 {
		return fmt.Errorf("The selected program did not report a valid %s version", product)
	}
	if err := c.check(ctx, product); err != nil {
		return err
	}
	c.version = string(match[1])
	return nil
}

// holdSavedNativeCLI holds the program a saved locator names now, after the
// vendor layout's follow.
func holdSavedNativeCLI(ctx context.Context, stored []string, follow func(context.Context, string) (string, error)) (*posixCLI, error) {
	selected, err := selectSavedImage(ctx, stored, followingImage(follow, holdNativeCLI))
	if err != nil {
		return nil, err
	}
	return &posixCLI{image: selected}, nil
}

func nativeCLIHome() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return home
}

// ClaudeCLI holds the selected native Claude Code program.
type ClaudeCLI struct{ posixCLI }

func (c *ClaudeCLI) Check(ctx context.Context) error {
	if c == nil {
		return errors.New("Code selection unavailable")
	}
	return c.check(ctx, "Claude Code")
}

func (c *ClaudeCLI) Close() error {
	if c == nil {
		return nil
	}
	return c.close()
}

func SelectClaudeCLI(ctx context.Context, probe func(context.Context, string) ([]byte, error)) (*ClaudeCLI, error) {
	selected, err := selectNativeCLI(ctx, "Claude Code", "claude", nativeCLICandidates("claude", nativeCLIHome(), os.Getenv("PATH")), claudeVersionLine, probe)
	if err != nil {
		return nil, err
	}
	return &ClaudeCLI{posixCLI: posixCLI{image: selected.image, version: selected.version}}, nil
}

func SelectClaudeSavedCLI(ctx context.Context, stored []string, probe func(context.Context, string) ([]byte, error)) (*ClaudeCLI, error) {
	if probe == nil {
		return nil, errors.New("saved Code command unavailable")
	}
	selected, err := HoldClaudeSavedCLI(ctx, stored)
	if err != nil {
		return nil, err
	}
	if err := checkCLIVersion(ctx, &selected.posixCLI, "Claude Code", claudeVersionLine, probe); err != nil {
		return nil, errors.Join(err, selected.Close())
	}
	// A followed version file is named by its version.
	if _, ok := claudePOSIXInstallRoot(selected.Program()); ok && filepath.Base(selected.Program()) != selected.version {
		return nil, errors.Join(errors.New("Code version differs from its version file"), selected.Close())
	}
	return selected, nil
}

func HoldClaudeSavedCLI(ctx context.Context, stored []string) (*ClaudeCLI, error) {
	held, err := holdSavedNativeCLI(ctx, stored, FollowClaudeCLI)
	if err != nil {
		return nil, err
	}
	return &ClaudeCLI{posixCLI: posixCLI{image: held.image}}, nil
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
type CodexCLI struct{ posixCLI }

func (c *CodexCLI) Check(ctx context.Context) error {
	if c == nil {
		return errors.New("Codex selection unavailable")
	}
	return c.check(ctx, "Codex CLI")
}

func (c *CodexCLI) Close() error {
	if c == nil {
		return nil
	}
	return c.close()
}

func SelectCodexCLI(ctx context.Context, probe func(context.Context, string) ([]byte, error)) (*CodexCLI, error) {
	selected, err := selectNativeCLI(ctx, "Codex CLI", "codex", nativeCLICandidates("codex", nativeCLIHome(), os.Getenv("PATH")), codexVersionLine, probe)
	if err != nil {
		return nil, err
	}
	return &CodexCLI{posixCLI: posixCLI{image: selected.image, version: selected.version}}, nil
}

func SelectCodexSavedCLI(ctx context.Context, stored []string, probe func(context.Context, string) ([]byte, error)) (*CodexCLI, error) {
	if probe == nil {
		return nil, errors.New("saved Codex command unavailable")
	}
	selected, err := HoldCodexSavedCLI(ctx, stored)
	if err != nil {
		return nil, err
	}
	if err := checkCLIVersion(ctx, &selected.posixCLI, "Codex CLI", codexVersionLine, probe); err != nil {
		return nil, errors.Join(err, selected.Close())
	}
	return selected, nil
}

func HoldCodexSavedCLI(ctx context.Context, stored []string) (*CodexCLI, error) {
	held, err := holdSavedNativeCLI(ctx, stored, FollowCodexCLI)
	if err != nil {
		return nil, err
	}
	return &CodexCLI{posixCLI: posixCLI{image: held.image}}, nil
}

// CodexDesktopRunning: Codex Desktop's registered package exists only on
// Windows.
func CodexDesktopRunning(context.Context) (bool, error) {
	return false, errors.New("Codex Desktop detection is unavailable on this system")
}

// FollowCodexCLI returns the path unchanged: Codex's native command keeps its
// path across updates here.
func FollowCodexCLI(_ context.Context, program string) (string, error) { return program, nil }
