//go:build darwin || linux

package hostprogram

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
// ELF executable for this machine. An npm install's
// command is a Node script, a shared interpreter, and is never selected.
// Candidates come in this order: ~/.local/bin, where native
// installers put their commands, then this process's PATH, then Homebrew and
// /usr/local. A command that is a link is resolved, and the file it names is
// held by file key. Two different native programs are ambiguous and refused.

// NativeCLI is the held native program of one vendor CLI and its version.
type NativeCLI struct {
	mu      sync.Mutex
	image   Program
	version string
	closed  bool
}

func (c *NativeCLI) Program() string { return c.image.Program() }
func (c *NativeCLI) FileKey() string { return c.image.FileKey() }
func (c *NativeCLI) Version() string { return c.version }

// CheckProduct checks the held program is still the selected one.
func (c *NativeCLI) CheckProduct(ctx context.Context, product string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.image == nil {
		return errors.New(product + " selection is closed")
	}
	return c.image.Check(ctx)
}

// Release closes the hold once.
func (c *NativeCLI) Release() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.image == nil {
		c.closed = true
		return nil
	}
	c.closed = true
	return c.image.Close()
}

// ErrScript marks a command that is a script, such as an npm install.
var ErrScript = errors.New("the command is a script, not a native program")

// HoldNative resolves program's links and holds the native executable it
// names. It runs nothing.
func HoldNative(ctx context.Context, program string) (Program, error) {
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
	fail := func(err error) (Program, error) {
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
		return fail(fmt.Errorf("%w: %s", ErrScript, resolved))
	}
	if identity.ScriptHostProgram(id.Path(), identity.Code{}) {
		return fail(fmt.Errorf("%w: %s", ErrScript, resolved))
	}
	image := AdoptImage(file, directory, id.Path(), id.Key())
	if err := image.Check(ctx); err != nil {
		return nil, errors.Join(err, image.Close())
	}
	return image, nil
}

// Candidates lists where a vendor command named name may be, in the
// order above. Relative PATH entries are skipped: they name no fixed place.
func Candidates(name, home, searchPath string) []string {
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

// SelectNative holds the one native program the candidates name and
// checks the version line it prints.
func SelectNative(ctx context.Context, product, name string, candidates []string, line *regexp.Regexp, probe func(context.Context, string) ([]byte, error)) (*NativeCLI, error) {
	if probe == nil {
		return nil, errors.New(product + " version check is unavailable")
	}
	var selected Program
	script := false
	fail := func(err error) (*NativeCLI, error) {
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
		image, err := HoldNative(ctx, program)
		if errors.Is(err, ErrScript) {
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
	result := &NativeCLI{image: selected}
	selected = nil
	if err := CheckVersion(ctx, result, product, line, probe); err != nil {
		return nil, errors.Join(err, result.Release())
	}
	return result, nil
}

// CheckVersion asks the held program its version and keeps it when line matches.
func CheckVersion(ctx context.Context, c *NativeCLI, product string, line *regexp.Regexp, probe func(context.Context, string) ([]byte, error)) error {
	if err := c.CheckProduct(ctx, product); err != nil {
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
	if err := c.CheckProduct(ctx, product); err != nil {
		return err
	}
	c.version = string(match[1])
	return nil
}

// HoldSaved holds the program a saved locator names now, after the
// vendor layout's follow.
func HoldSaved(ctx context.Context, stored []string, follow func(context.Context, string) (string, error)) (*NativeCLI, error) {
	selected, err := SelectSaved(ctx, stored, Following(follow, HoldNative))
	if err != nil {
		return nil, err
	}
	return &NativeCLI{image: selected}, nil
}
