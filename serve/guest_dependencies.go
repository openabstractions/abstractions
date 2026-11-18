package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"

	"github.com/openabstractions/abstraction-cas/go"
	"github.com/openabstractions/abstraction-identity/fileid"
)

const guestDependencyRecordLimit = 16 << 10

var (
	guestPackageName    = regexp.MustCompile(`^(@[a-zA-Z0-9][a-zA-Z0-9._-]*/)?[a-zA-Z0-9][a-zA-Z0-9._-]*$`)
	guestPackageVersion = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(-[a-zA-Z0-9.-]+)?(\+[a-zA-Z0-9.-]+)?$`)
)

// seedGuestDependencies gives the box's offline package loader the selected
// installer's dependency declarations. Predecessor and manually selected
// plugin layouts supply the same facts from their package manifests.
func seedGuestDependencies(ctx context.Context, configDir, pluginRoot, pluginManifest string) ([]string, error) {
	carried, err := preparedGuestDependencies(ctx, filepath.Dir(pluginManifest))
	if err != nil {
		return nil, err
	}
	if carried == nil {
		carried, err = legacyGuestDependencies(pluginRoot, pluginManifest)
		if err != nil || len(carried) == 0 {
			return nil, err
		}
	}
	if len(carried) != 0 {
		if err := os.MkdirAll(filepath.Join(configDir, "node_modules"), 0o700); err != nil {
			return nil, err
		}
	}
	// An explicitly empty roster clears the owned manifests in a reused home.
	lock := map[string]any{"lockfileVersion": 3, "requires": true,
		"packages": map[string]any{"": map[string]any{"dependencies": carried}}}
	manifest := map[string]any{"private": true, "dependencies": carried}
	for _, record := range []struct {
		name  string
		value any
	}{{"package-lock.json", lock}, {"package.json", manifest}} {
		data, err := json.MarshalIndent(record.value, "", "  ")
		if err != nil {
			return nil, err
		}
		// Indented npm documents can be larger than their compact source.
		if err := cas.ChangeLimitContext(ctx, filepath.Join(configDir, record.name), 4*guestDependencyRecordLimit,
			func([]byte) ([]byte, error) { return append(data, '\n'), nil }); err != nil {
			return nil, err
		}
	}
	var names []string
	for name, version := range carried {
		names = append(names, name+"@"+version)
	}
	sort.Strings(names)
	return names, nil
}

// preparedGuestDependencies reads the installer's data-only roster from the
// selected plugin folder. A missing record keeps the old-layout path.
func preparedGuestDependencies(ctx context.Context, plugin string) (map[string]string, error) {
	path := filepath.Join(plugin, "installer", "guest-dependencies.json")
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	held, err := fileid.Open(ctx, fileid.Self, path, fileid.Options{Links: fileid.RefuseLinks, Read: true})
	if err != nil {
		return nil, err
	}
	defer held.Close()
	info, err := held.File().Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || held.FileID().Links() != 1 {
		return nil, fmt.Errorf("%s: expected one regular file", path)
	}
	raw, err := io.ReadAll(io.LimitReader(held.File(), guestDependencyRecordLimit+1))
	if err != nil {
		return nil, err
	}
	var carried map[string]string
	if len(raw) > guestDependencyRecordLimit || json.Unmarshal(raw, &carried) != nil || carried == nil || refuseDuplicateNames(raw) != nil {
		return nil, fmt.Errorf("%s: invalid guest dependency record", path)
	}
	for name, version := range carried {
		if !guestPackageName.MatchString(name) || !guestPackageVersion.MatchString(version) {
			return nil, fmt.Errorf("%s: invalid package name or version", path)
		}
	}
	return carried, nil
}

// legacyGuestDependencies is the predecessor npm layout. A missing package
// contributes no dependency, and the version comes from the actual package.
func legacyGuestDependencies(pluginRoot, pluginManifest string) (map[string]string, error) {
	var plugin struct {
		Peers map[string]string `json:"peerDependencies"`
	}
	raw, err := os.ReadFile(pluginManifest)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &plugin); err != nil {
		return nil, fmt.Errorf("%s: %w", pluginManifest, err)
	}
	carried := map[string]string{}
	for name := range plugin.Peers {
		if !guestPackageName.MatchString(name) {
			return nil, fmt.Errorf("%s: invalid peer package name", pluginManifest)
		}
		var peer struct {
			Name    string `json:"name"`
			Version string `json:"version"`
		}
		raw, err := os.ReadFile(filepath.Join(pluginRoot, "node_modules", filepath.FromSlash(name), "package.json"))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if json.Unmarshal(raw, &peer) != nil || peer.Name != name || peer.Version == "" {
			return nil, fmt.Errorf("the plugin package's %s has no matching name and version", name)
		}
		carried[name] = peer.Version
	}
	return carried, nil
}
