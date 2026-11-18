package setupio

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"sort"
	"strings"

	cas "github.com/openabstractions/abstraction-cas/go"
	casapi "github.com/openabstractions/abstraction-cas/go/api"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-identity/go/privatedir"
)

// ErrCopyDiffers is a host's installed copy of a plugin that is missing,
// changed meanwhile, or holds other bytes than the files given.
var ErrCopyDiffers = errors.New("the host's installed plugin copy differs")

// WritePiecesPrivate writes files, named by slash paths below root, into
// root. Root and every folder below it are private to this account. Each
// file is replaced through cas from its base: bases[name] when bases is
// given, else the file's current bytes. A file whose base already equals its
// bytes stays. check runs before each folder and file and ends the write on
// an error. changed reports whether a file was written.
func WritePiecesPrivate(ctx context.Context, root string, files, bases map[string][]byte, limit int64, check func() error) (changed bool, err error) {
	if check == nil {
		check = func() error { return nil }
	}
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	if err := check(); err != nil {
		return false, err
	}
	if err := privatedir.Ensure(root); err != nil {
		return false, err
	}
	for _, name := range names {
		rel := filepath.FromSlash(name)
		if !filepath.IsLocal(rel) {
			return changed, errors.New("plugin file name leaves its folder")
		}
		dir := root
		for _, part := range strings.Split(filepath.Dir(rel), string(filepath.Separator)) {
			if part == "." {
				continue
			}
			dir = filepath.Join(dir, part)
			if err := check(); err != nil {
				return changed, err
			}
			if err := privatedir.Ensure(dir); err != nil {
				return changed, err
			}
		}
		if err := check(); err != nil {
			return changed, err
		}
		path := filepath.Join(root, rel)
		base, ok := bases[name]
		if bases == nil {
			if base, err = cas.ReadLimitContext(ctx, path, limit); err != nil {
				return changed, err
			}
			ok = true
		}
		if ok && base != nil && bytes.Equal(base, files[name]) {
			continue
		}
		if err := (casapi.BoundedFileStore{MaxBytes: limit}).WriteContext(ctx, path, casapi.Value{Data: base}, files[name]); err != nil {
			return changed, err
		}
		changed = true
	}
	return changed, nil
}

// ReadHeld reads the held file h: a regular file with one link, of at most
// limit bytes.
func ReadHeld(ctx context.Context, h fileid.Handle, limit int64) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	info, err := h.File().Stat()
	if err != nil || !info.Mode().IsRegular() || h.FileID().Links() != 1 {
		return nil, errors.New("plugin file must be regular and single-link")
	}
	b, err := io.ReadAll(io.LimitReader(h.File(), limit+1))
	if err != nil || int64(len(b)) > limit {
		return nil, errors.New("plugin file unavailable or oversized")
	}
	return b, ctx.Err()
}

// VerifyCopy reports whether folder holds each file whose name starts with
// prefix, at its name without prefix, with the same bytes, read through held
// handles that refuse links. Folder must stay the same folder throughout.
func VerifyCopy(ctx context.Context, folder string, files map[string][]byte, prefix string, limit int64) error {
	directory, _, err := Open(ctx, folder, true)
	if err != nil {
		return ErrCopyDiffers
	}
	defer directory.Close()
	for name, expected := range files {
		if !strings.HasPrefix(name, prefix) {
			continue
		}
		rel := filepath.FromSlash(strings.TrimPrefix(name, prefix))
		h, err := directory.Beneath(rel, fileid.Options{Links: fileid.RefuseLinks, Read: true})
		if err != nil {
			return ErrCopyDiffers
		}
		actual, readErr := ReadHeld(ctx, h, limit)
		current, currentErr := directory.Beneath(rel, fileid.Options{Links: fileid.RefuseLinks})
		same := currentErr == nil && current.FileID().Equal(h.FileID())
		if currentErr == nil {
			current.Close()
		}
		h.Close()
		if readErr != nil || !same || !bytes.Equal(actual, expected) {
			return ErrCopyDiffers
		}
	}
	if !Current(ctx, []IdentityRef{directory}) {
		return ErrCopyDiffers
	}
	return nil
}

// InstalledPluginFolder is the folder a plugin host's registry,
// <home>/plugins/installed_plugins.json in format version 2, names for the
// plugin id in scope and project at version. The folder must be the host's
// cache folder <home>/plugins/cache/<marketplace>/<plugin>/<version> or
// source, and the registry must name it once and stay unchanged while read.
func InstalledPluginFolder(ctx context.Context, home, id, scope, project, version, source, entryPath string, limit int64) (string, error) {
	if version == "" || version == "." || version == ".." || len(version) > 128 || filepath.Base(version) != version || strings.ContainsAny(version, `/\:`) {
		return "", errors.New("invalid installed plugin generation")
	}
	plugin, market, ok := strings.Cut(id, "@")
	if !ok || plugin == "" || market == "" || !filepath.IsLocal(plugin) || !filepath.IsLocal(market) {
		return "", errors.New("invalid plugin id")
	}
	directory, _, err := Open(ctx, home, true)
	if err != nil {
		return "", errors.Join(ErrCopyDiffers, errors.New("plugin registry unavailable"))
	}
	defer directory.Close()
	registryName := filepath.Join("plugins", "installed_plugins.json")
	registry, err := directory.Beneath(registryName, fileid.Options{Links: fileid.RefuseLinks, Read: true})
	if err != nil {
		return "", errors.Join(ErrCopyDiffers, errors.New("plugin registry unavailable"))
	}
	defer registry.Close()
	raw, err := ReadHeld(ctx, registry, limit)
	if err != nil {
		return "", err
	}
	var record struct {
		Version int `json:"version"`
		Plugins map[string][]struct {
			Scope       string `json:"scope"`
			ProjectPath string `json:"projectPath"`
			InstallPath string `json:"installPath"`
			Version     string `json:"version"`
		} `json:"plugins"`
	}
	if json.Unmarshal(raw, &record) != nil || record.Version != 2 {
		return "", errors.New("plugin registry format unavailable; update required")
	}
	expected := filepath.Join(home, "plugins", "cache", market, plugin, version)
	matches := 0
	selected := ""
	for _, row := range record.Plugins[id] {
		if row.Scope != scope || row.ProjectPath != project {
			continue
		}
		matches++
		selected = filepath.Clean(row.InstallPath)
		if row.Version != version || selected != expected && selected != source {
			return "", errors.New("installed plugin provenance differs; preserved")
		}
	}
	if matches != 1 || entryPath != "" && filepath.Clean(entryPath) != selected {
		return "", errors.New("installed plugin path missing or ambiguous; update required")
	}
	current, err := directory.Beneath(registryName, fileid.Options{Links: fileid.RefuseLinks, Read: true})
	if err != nil {
		return "", errors.New("plugin registry changed")
	}
	defer current.Close()
	currentRaw, readErr := ReadHeld(ctx, current, limit)
	if readErr != nil || !bytes.Equal(currentRaw, raw) || current.FileID().Key() != registry.FileID().Key() {
		return "", errors.New("plugin registry changed")
	}
	return selected, nil
}
