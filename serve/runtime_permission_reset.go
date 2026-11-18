package main

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	cas "github.com/openabstractions/abstraction-cas/go"
	identity "github.com/openabstractions/abstraction-identity"
	rights "github.com/openabstractions/abstraction-rights/go"
)

const (
	resetManifestSuffix = ".manifest.json"
	resetBackupInfix    = ".oa-reset-"
	maxResetManifests   = 32
	maxResetManifest    = 1 << 20 // The reset owner's existing restore limit.
)

// The startup check is read-only. The installed runtime already holds the
// reset command's shared lifecycle lock. roaming names the account's roaming
// folder (runtimeRights.resetRoaming).
func holdForUnfinishedReset(ctx context.Context, state string, roaming func() (string, error)) bool {
	if runtime.GOOS != "windows" {
		return false
	}
	paths, parents, err := resetJournalFolders(state, roaming)
	if err != nil {
		return true
	}
	providers := filepath.Join(state, providersDir)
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

// resetJournalFolders is the reset inventory a startup check reads and each
// folder a reset journal can sit in, with the inventory names it holds. The
// providers folder's journals name any .json declaration.
func resetJournalFolders(state string, roaming func() (string, error)) ([]string, map[string][]string, error) {
	folder, err := roaming()
	if err != nil {
		return nil, nil, err
	}
	paths := append(fixedSettingsPaths(state, folder), nativeRegistrationPath(state))
	parents := map[string][]string{filepath.Join(state, providersDir): nil}
	for _, path := range paths {
		parent := filepath.Dir(path)
		parents[parent] = append(parents[parent], filepath.Base(path))
	}
	return paths, parents, nil
}

// policyResetBeforeRecord returns the stamp of a completed factory reset, by
// this release or an earlier one, that moved the saved policy aside while the
// integrity record at record and the policy's audit have seen nothing newer
// (rights.IntegrityAtOrBefore). Its journal names the policy, the policy is
// absent and its backup is in place. A 0.9.0 reset left the record and the
// audit behind, and this tells that reset apart from a lost policy by
// content, never by clock: any audited edit after the reset ends the proof.
// A later reset moves the record too; its journal then names the record, and
// the record's backup is compared in its place. Empty when nothing proves
// such a reset.
func policyResetBeforeRecord(ctx context.Context, state string, roaming func() (string, error), record string) string {
	_, parents, err := resetJournalFolders(state, roaming)
	if err != nil {
		return ""
	}
	policy := filepath.Join(state, "rights", "decisions.json")
	count, stamp := 0, ""
	for parent, names := range parents {
		// The scan's own result also reports a folder replaced while it was
		// read; only a matching journal proves the reset.
		_, err := inspectResetManifestDirectory(ctx, parent, names, func(journal string) bool {
			count++
			if count <= maxResetManifests {
				stamp = resetMovedPolicyBeforeRecord(ctx, journal, policy, record)
			}
			return stamp != ""
		})
		if stamp != "" {
			if err != nil || ctx.Err() != nil {
				return ""
			}
			return stamp
		}
	}
	return ""
}

func resetMovedPolicyBeforeRecord(ctx context.Context, journal, policy, record string) string {
	data, err := readAccountResetManifest(ctx, journal)
	var m resetManifest
	if err != nil || json.Unmarshal(data, &m) != nil || m.Version != 1 || len(m.Entries) == 0 || m.Created == "" ||
		strings.ContainsAny(m.Created, "/\\:") || !identity.SamePathName(journal, m.Entries[0].Backup+resetManifestSuffix) {
		return ""
	}
	kept, err := savedResetPathExists(ctx, record)
	if err != nil {
		return ""
	}
	if !kept {
		at := slices.IndexFunc(m.Entries, func(entry resetTarget) bool {
			return identity.SamePathName(entry.Path, record) && entry.Backup == entry.Path+resetBackupInfix+m.Created
		})
		if at < 0 {
			return ""
		}
		record = m.Entries[at].Backup
		if saved, err := savedResetPathExists(ctx, record); err != nil || !saved {
			return ""
		}
	}
	for _, entry := range m.Entries {
		if !identity.SamePathName(entry.Path, policy) || entry.Backup != entry.Path+resetBackupInfix+m.Created {
			continue
		}
		exists, err := savedResetPathExists(ctx, entry.Path)
		if err != nil || exists {
			return ""
		}
		backup, err := savedResetPathExists(ctx, entry.Backup)
		if err != nil || !backup || !rights.IntegrityAtOrBefore(ctx, record, entry.Backup, rights.AuditPathFor(policy)) {
			return ""
		}
		return m.Created
	}
	return ""
}

func inspectResetManifestDirectory(ctx context.Context, parent string, names []string, inspect func(string) bool) (bool, error) {
	if err := oasetup.ResetSafePath(ctx, parent); err != nil {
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
	if err := oasetup.ResetSafePath(ctx, path); err != nil {
		return nil, err
	}
	return cas.ReadLimitContext(ctx, path, maxResetManifest)
}

func savedResetPathExists(ctx context.Context, path string) (bool, error) {
	if err := oasetup.ResetSafePath(ctx, path); err != nil {
		return false, err
	}
	_, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}
