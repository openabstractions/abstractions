package plug

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"sync"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/runtime/packaged"
)

// EntryName is the MCP server entry an agent host's configuration holds: the
// entry that starts the plug.
const EntryName = "OpenAbstractions"

// MetaTitle is the _meta key an agent host puts on oa_chat_start: the chat's
// title. A Host's ChatOf reads it.
const MetaTitle = "openabstractions/chat_title"

// Installed is an agent host's command-line program: its executable and the
// installation it belongs to across updates.
type Installed struct {
	Path    string
	Install string
}

// Result is one finished run of an agent host's command line.
type Result struct {
	Code           int
	Output, Errors []byte
}

// DeclaredProgram finds the program your Panel manifest's agent_host
// declares: an absolute path whose publisher is agent_host.signer.
// Version is empty; your Host reads it.
// ErrNotFound: no such program is installed.
// ErrUnavailable: it cannot be told now.
//
// It looks first where agent_host places the program: inside the
// registered package of package_family, inside the bundle of bundle_id, or
// under the account's local application data. Then it looks for the
// program's file name in each absolute PATH entry, in PATH order. The first
// file whose publisher is the signer wins; a file of another publisher is
// skipped with one log line. A publisher that cannot be read now ends the
// search with ErrUnavailable. Where the plug cannot read a publisher (macOS
// and Linux for now), or agent_host names no signer, it answers ErrNotFound
// and writes one log line.
func DeclaredProgram(ctx context.Context) (Program, error) {
	if memo, ok := ctx.Value(declaredReadKey{}).(*declaredRead); ok {
		memo.once.Do(func() { memo.program, memo.err = declaredProgram(ctx) })
		return memo.program, memo.err
	}
	return declaredProgram(ctx)
}

// declaredReadKey carries one connection read's declaredRead.
type declaredReadKey struct{}

// declaredRead is the declared program as one connection read found it:
// its Program, Running and Connection facts read the program's publisher
// once.
type declaredRead struct {
	once    sync.Once
	program Program
	err     error
}

// withDeclaredRead makes every DeclaredProgram under ctx share one lookup.
func withDeclaredRead(ctx context.Context) context.Context {
	return context.WithValue(ctx, declaredReadKey{}, &declaredRead{})
}

func declaredProgram(ctx context.Context) (Program, error) {
	d := declared.Load()
	if d == nil || d.agent == nil || d.agent.Program == "" {
		return Program{}, ErrNotFound
	}
	if !checksPublisher || d.agent.Signer == "" {
		slog.WarnContext(ctx, "agent plug finds no declared program: its publisher cannot be checked here", "program", d.agent.Program)
		return Program{}, ErrNotFound
	}
	agent := d.agent
	if path, install, err := declaredPlace(ctx, agent); err != nil {
		return Program{}, err
	} else if path != "" {
		if ok, err := declaredFile(ctx, path, agent.Signer); err != nil {
			return Program{}, err
		} else if ok {
			return Program{Path: path, Install: install}, nil
		}
	}
	base := filepath.Base(filepath.FromSlash(agent.Program))
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if ctx.Err() != nil {
			return Program{}, ErrUnavailable
		}
		if dir == "" || !filepath.IsAbs(dir) {
			continue
		}
		path := filepath.Join(dir, base)
		if ok, err := declaredFile(ctx, path, agent.Signer); err != nil {
			return Program{}, err
		} else if ok {
			return Program{Path: path, Install: dir}, nil
		}
	}
	return Program{}, ErrNotFound
}

// bundleFolder finds the folder of the bundle registered for id whose
// program carries signer; tests replace it.
var bundleFolder = func(ctx context.Context, id, program, signer string) (string, bool) {
	root, err := packaged.SignedBundleRoot(ctx, id, program, signer)
	return root, err == nil
}

// packageRegistrations reads a package family's registered packages.
var packageRegistrations = packaged.Registrations

// declaredPlace is where agent_host places its program, and its Install,
// or "" when that place holds no package. Two registrations of one family
// answer ErrUnavailable: a package is updating.
func declaredPlace(ctx context.Context, agent *registration.AgentHost) (path, install string, err error) {
	program := filepath.FromSlash(agent.Program)
	switch {
	case agent.PackageFamily != "":
		rows, err := packageRegistrations(ctx, agent.PackageFamily)
		if err != nil {
			return "", "", ErrUnavailable
		}
		switch len(rows) {
		case 0:
			return "", "", nil
		case 1:
			return filepath.Join(rows[0].Path, program), agent.PackageFamily, nil
		}
		return "", "", ErrUnavailable
	case agent.BundleID != "":
		root, ok := bundleFolder(ctx, agent.BundleID, agent.Program, agent.Signer)
		if !ok {
			return "", "", nil
		}
		return filepath.Join(root, program), agent.BundleID, nil
	}
	local, err := localAppData()
	if err != nil || local == "" {
		return "", "", nil
	}
	path = filepath.Join(local, program)
	return path, filepath.Dir(path), nil
}

// declaredFile reports whether path is a regular file whose publisher is
// signer. A missing file and another publisher are false; a publisher that
// cannot be read is ErrUnavailable.
func declaredFile(ctx context.Context, path, signer string) (bool, error) {
	if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
		return false, nil
	}
	held, err := holdProgram(ctx, path, signer)
	switch {
	case errors.Is(err, ErrNotDeclared):
		return false, nil
	case err != nil:
		if errors.Is(err, ErrUnavailable) {
			return false, ErrUnavailable
		}
		// The file went away between the look and the hold.
		return false, nil
	}
	_ = held.Close()
	return true, nil
}
