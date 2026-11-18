package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	cas "github.com/openabstractions/abstraction-cas/go"
	identity "github.com/openabstractions/abstraction-identity"
)

const (
	resetManifestSuffix = ".manifest.json"
	resetBackupInfix    = ".oa-reset-"
	maxResetManifests   = 32
	maxResetManifest    = 1 << 20 // The reset owner's existing restore limit.
)

// The startup check is read-only. The installed runtime already holds the
// reset command's shared lifecycle lock. Explicit private runtimes inspect
// only their own state tree, including when started by a fixture.
func holdForUnfinishedReset(ctx context.Context, state string, private bool) bool {
	if runtime.GOOS != "windows" {
		return false
	}
	var roaming string
	if !private {
		roots, err := settingsAccountRoots()
		if err != nil {
			return true
		}
		roaming = roots.Roaming
	}
	paths := append(fixedSettingsPaths(state, roaming), nativeRegistrationPath(state))
	providers := filepath.Join(state, providersDir)
	parents := map[string][]string{providers: nil}
	for _, path := range paths {
		parent := filepath.Dir(path)
		parents[parent] = append(parents[parent], filepath.Base(path))
	}
	count := 0
	for parent, names := range parents {
		hold, err := inspectResetManifestDirectory(ctx, parent, names, func(journal string) bool {
			count++
			return count > maxResetManifests || inspectResetManifest(ctx, state, paths, providers, journal)
		})
		if err != nil || hold {
			return true
		}
	}
	return ctx.Err() != nil
}

func inspectResetManifestDirectory(ctx context.Context, parent string, names []string, inspect func(string) bool) (bool, error) {
	if err := resetSafePath(ctx, parent); err != nil {
		return false, err
	}
	before, err := os.Lstat(parent)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil || !before.IsDir() {
		return true, err
	}
	dir, err := os.Open(parent)
	if err != nil {
		return false, err
	}
	defer dir.Close()
	if held, err := dir.Stat(); err != nil || !os.SameFile(before, held) {
		return true, err
	}
	for err == nil {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		var entries []os.DirEntry
		entries, err = dir.ReadDir(maxResetManifests)
		for _, entry := range entries {
			name := entry.Name()
			base, stamp, candidate := strings.Cut(strings.ToLower(name), resetBackupInfix)
			if !candidate || !strings.HasSuffix(stamp, resetManifestSuffix) {
				continue
			}
			matches := slices.ContainsFunc(names, func(expected string) bool { return strings.EqualFold(expected, base) })
			if len(names) == 0 {
				matches = strings.HasSuffix(base, ".json")
			}
			if matches && inspect(filepath.Join(parent, name)) {
				return true, nil
			}
		}
	}
	if !errors.Is(err, io.EOF) {
		return false, err
	}
	after, err := os.Lstat(parent)
	return err != nil || !os.SameFile(before, after), err
}

func inspectResetManifest(ctx context.Context, state string, paths []string, providers, journal string) bool {
	data, err := readAccountResetManifest(ctx, journal)
	var m resetManifest
	if err != nil || json.Unmarshal(data, &m) != nil || m.Version != 1 || m.Created == "" ||
		strings.ContainsAny(m.Created, "/\\:") || len(m.Entries) == 0 || len(m.Entries) > len(paths)+maxProviders ||
		!identity.SamePathName(journal, m.Entries[0].Backup+resetManifestSuffix) {
		return true
	}
	var movedCritical, neverMoved bool
	seen := make([]string, 0, len(m.Entries))
	criticalPaths := []string{
		filepath.Join(state, "rights", "decisions.json"),
		filepath.Join(state, "rights", defaultsMarkerFile),
		nativeRegistrationPath(state),
	}
	for _, entry := range m.Entries {
		allowed := slices.ContainsFunc(paths, func(path string) bool { return identity.SamePathName(path, entry.Path) })
		if !allowed {
			allowed = identity.SamePathName(filepath.Dir(entry.Path), providers) && strings.HasSuffix(entry.Path, ".json")
		}
		if !allowed || filepath.Clean(entry.Path) != entry.Path || entry.Backup != entry.Path+resetBackupInfix+m.Created ||
			slices.ContainsFunc(seen, func(path string) bool { return resetPathsOverlap(path, entry.Path) }) {
			return true
		}
		seen = append(seen, entry.Path)
		exists, err := savedResetPathExists(ctx, entry.Path)
		if err != nil {
			return true
		}
		backup, err := savedResetPathExists(ctx, entry.Backup)
		if err != nil {
			return true
		}
		if exists && !backup {
			neverMoved = true
		}
		if !exists && backup {
			movedCritical = movedCritical || slices.ContainsFunc(criticalPaths, func(path string) bool {
				return identity.SamePathName(entry.Path, path)
			})
		}
	}
	return movedCritical && neverMoved
}

func readAccountResetManifest(ctx context.Context, path string) ([]byte, error) {
	if err := resetSafePath(ctx, path); err != nil {
		return nil, err
	}
	return cas.ReadLimitContext(ctx, path, maxResetManifest)
}

func savedResetPathExists(ctx context.Context, path string) (bool, error) {
	if err := resetSafePath(ctx, path); err != nil {
		return false, err
	}
	_, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}
