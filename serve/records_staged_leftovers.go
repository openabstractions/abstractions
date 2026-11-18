package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// stageLeftover matches the name an atomic write stages its bytes under
// beside its target: the target's name, a dot, a unique part of letters,
// digits and underscores, and ".tmp".
var stageLeftover = regexp.MustCompile(`^(.+)\.[A-Za-z0-9_]+\.tmp$`)

// stageLeftoverTarget is the target name of an interrupted atomic write that
// left name behind, or "" when name is no such leftover.
func stageLeftoverTarget(name string) string {
	m := stageLeftover.FindStringSubmatch(name)
	if m == nil || strings.ContainsAny(m[1], `/\`) {
		return ""
	}
	return m[1]
}

// removeStageLeftover removes dir/name when it is the leftover of an
// interrupted atomic write in dir and its target is a whole regular file
// there: the write never took effect, and the target still holds the store's
// state. It writes one log line naming store and name, and reports whether
// it removed the leftover.
func removeStageLeftover(store, dir, name string) bool {
	target := stageLeftoverTarget(name)
	if target == "" {
		return false
	}
	if !stageTargetWhole(filepath.Join(dir, target)) {
		return false
	}
	if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
		complain(fmt.Sprintf("%s: the leftover %s of an interrupted write of %s could not be removed: %v", store, name, target, err))
		return false
	}
	complain(fmt.Sprintf("%s: removed %s, the leftover of an interrupted write of %s", store, name, target))
	return true
}

// stageTargetWhole reports whether path is a non-empty regular file whose
// bytes, for a JSON record, parse whole.
func stageTargetWhole(path string) bool {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return false
	}
	if !strings.HasSuffix(path, ".json") {
		return true
	}
	b, err := readBounded(path, 64<<20)
	return err == nil && json.Valid(b)
}

// healStageLeftovers removes each set-aside item in folder that holds only
// the leftover of an interrupted atomic write of a file of store's folder
// dir, with one log line each. An earlier version set such leftovers aside.
func healStageLeftovers(store, dir, folder string) {
	items, metas, err := readSetAsideItems(folder)
	if err != nil {
		return
	}
	for i, m := range metas {
		target := stageLeftoverTarget(m.Name)
		if m.Kind != "file" || target == "" || len(m.HoldNames)+len(m.HoldPrograms) != 0 || m.HoldImports {
			continue
		}
		files := setAsideFiles(items[i])
		if len(files) > 1 || len(files) == 1 && files[0] != m.Name {
			continue
		}
		info, err := os.Lstat(filepath.Join(dir, target))
		if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			continue
		}
		for _, f := range files {
			//unchecked: a file that stays keeps the item listed; the next start tries again
			os.Remove(filepath.Join(items[i], f))
		}
		closeSetAsideItem(items[i])
		complain(fmt.Sprintf("%s: removed the set-aside %s, the leftover of an interrupted write of %s", store, m.Name, target))
	}
}

// processStarted is when this process started.
var processStarted = time.Now()

// healStateWrites runs healStagedWrites in every folder of the state tree at
// start, before any store reads it. It never follows a link or junction. It
// skips the set-aside folders, whose contents are kept as they are, and the
// jobs and held folders.
func healStateWrites(ctx context.Context, state string) {
	//unchecked: a folder that cannot be walked is healed by its store's own read
	filepath.WalkDir(state, func(path string, d os.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return nil
		}
		if strings.HasSuffix(d.Name(), setAsideFolderSuffix) {
			return filepath.SkipDir
		}
		// Jobs and held files are many and keep their own staged files.
		if path != state && (d.Name() == "jobs" || d.Name() == "held") {
			return filepath.SkipDir
		}
		rel, relErr := filepath.Rel(state, path)
		if relErr != nil {
			rel = path
		}
		healStagedWrites(ctx, filepath.ToSlash(rel), path)
		return nil
	})
}

// healStagedWrites clears, in one record folder dir, what a save cut off
// by a stop, a restart or a power loss left behind, before the store reads
// the folder. A leftover <target>.<unique>.tmp is a write that never took
// effect. When its target is a whole regular file, the leftover goes, under
// the target's record lock, with one log line. Otherwise the leftover stays,
// with one log line naming it: a missing target may be a removal on purpose,
// and a damaged one keeps its bytes. A leftover never takes a record's place.
func healStagedWrites(ctx context.Context, store, dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		target := stageLeftoverTarget(e.Name())
		if target == "" || !e.Type().IsRegular() {
			continue
		}
		// A leftover written since this process started may belong to a
		// live write.
		if info, err := e.Info(); err != nil || !info.ModTime().Before(processStarted) {
			continue
		}
		if !stageTargetWhole(filepath.Join(dir, target)) {
			complain(fmt.Sprintf("%s: kept %s, the leftover of an interrupted write of %s, which is missing or damaged", store, e.Name(), target))
			continue
		}
		// The target's record lock keeps a live writer's staged copy.
		release, held, err := lockRecord(ctx, filepath.Join(dir, target))
		if err != nil || held {
			continue
		}
		removeStageLeftover(store, dir, e.Name())
		release()
	}
}
