package main

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	cas "github.com/openabstractions/abstraction-cas/go"
	"github.com/openabstractions/abstraction-identity/fileid"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
)

// recordLockWait bounds how long a retention pass waits for one record's CAS
// lock. A lock held longer is a live writer's, and the record stays.
var recordLockWait = 2 * time.Second

// stagedSweepAge is the least age of a staged replacement a pass asks
// cas.Sweep to remove; the pass waits tmp_max_retention when that is longer.
// A live writer stages and renames within one CAS change, so an older staged
// file is a killed writer's.
const stagedSweepAge = time.Hour

// recordFolder resolves one service-owned record folder for a retention pass.
// A folder reached through a junction or symbolic link anywhere on its path
// is refused, so no removal ever follows a link. A missing folder answers "".
func recordFolder(ctx context.Context, dir string) (string, error) {
	id, err := fileid.Resolve(ctx, fileid.Self, dir, fileid.Options{Links: fileid.RefuseLinks})
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	info, err := os.Lstat(id.Path())
	if err != nil {
		return "", err
	}
	if !info.IsDir() || info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
		return "", errors.New("retention: record folder is not a plain folder")
	}
	return id.Path(), nil
}

// plainRecordEntries lists the regular files of a resolved record folder.
// Links, junctions, folders and other kinds of entry are never listed.
func plainRecordEntries(folder string) ([]os.DirEntry, error) {
	entries, err := os.ReadDir(folder)
	if err != nil {
		return nil, err
	}
	out := entries[:0]
	for _, entry := range entries {
		if entry.Type().IsRegular() {
			out = append(out, entry)
		}
	}
	return out, nil
}

// lockRecord takes path's CAS lock for at most recordLockWait. A lock that
// stays held answers held and no error: its record is in use.
func lockRecord(ctx context.Context, path string) (release func(), held bool, err error) {
	wait, cancel := context.WithTimeout(ctx, recordLockWait)
	defer cancel()
	release, err = cas.LockContext(wait, path, false)
	if err != nil && ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
		return nil, true, nil
	}
	return release, false, err
}

// removeRecordFile removes the record at path under its CAS lock when the
// bytes it holds still satisfy remove, then removes the record's lock file.
// It reports whether the record was removed. A held lock, a changed record or
// an entry that is not a regular file leaves everything in place.
func removeRecordFile(ctx context.Context, path string, limit int64, remove func(raw []byte) bool) (bool, error) {
	release, held, err := lockRecord(ctx, path)
	if err != nil || held {
		return false, err
	}
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		_, err := dropRecordLock(path, release)
		return false, err
	}
	if err != nil || !info.Mode().IsRegular() {
		release()
		if err == nil {
			err = errors.New("retention: record is not a regular file")
		}
		return false, err
	}
	raw, err := cas.ReadLimitContext(ctx, path, limit)
	if err != nil || raw == nil || !remove(raw) {
		release()
		return false, err
	}
	if err := os.Remove(path); err != nil {
		release()
		if lockInUse(err) {
			// A reader has the record open; the next pass tries again.
			runtimeDiagnostic(logstore.LevelInfo, "retention: "+filepath.Join(filepath.Base(filepath.Dir(path)), filepath.Base(path))+" is in use; the next pass removes it")
			return false, nil
		}
		return false, err
	}
	_, err = dropRecordLock(path, release)
	return true, err
}

// removeStaleLock removes path's lock file when path itself is absent and
// no process holds or waits on the lock.
func removeStaleLock(ctx context.Context, path string) (bool, error) {
	release, held, err := lockRecord(ctx, path)
	if err != nil || held {
		return false, err
	}
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		release()
		return false, err
	}
	return dropRecordLock(path, release)
}

// dropRecordLock removes the lock file of a record that no longer exists and
// ends the hold release represents, and reports whether it removed the lock
// file. Its caller holds the lock and has seen the record absent; removing
// the lock file is the last act of that hold.
//
// Only folders whose every writer is serve's Go CAS writer reach here (the
// message store). On Windows a Go or Python lock handle shares no delete, so
// the file is deleted after the hold ends and the delete fails while any
// process has it open; such a lock stays. Elsewhere the file is unlinked
// while the hold lasts: a Go writer that opened it earlier finds, once it
// acquires it, that the path names another file or none, and reopens the
// path (cas lockStillNamed). The Python and C++ writers make no such check,
// and the C++ writer shares delete on Windows: a folder they write is never
// passed here.
func dropRecordLock(path string, release func()) (bool, error) {
	lock := path + ".lock"
	if info, err := os.Lstat(lock); err != nil || !info.Mode().IsRegular() {
		release()
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		if err == nil {
			err = errors.New("retention: lock is not a regular file")
		}
		return false, err
	}
	if runtime.GOOS != "windows" {
		err := os.Remove(lock)
		release()
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return err == nil, err
	}
	release()
	err := os.Remove(lock)
	if errors.Is(err, fs.ErrNotExist) || lockInUse(err) {
		return false, nil
	}
	return err == nil, err
}

// stagedTarget names the record a killed writer's staged replacement belongs
// to: <target>.<unique>.tmp with a unique part of letters, digits and
// underscores, as cas.Sweep matches it.
func stagedTarget(name string) (string, bool) {
	rest, ok := strings.CutSuffix(name, ".tmp")
	if !ok {
		return "", false
	}
	dot := strings.LastIndexByte(rest, '.')
	if dot <= 0 || dot == len(rest)-1 {
		return "", false
	}
	for _, r := range rest[dot+1:] {
		if !(r == '_' || '0' <= r && r <= '9' || 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z') {
			return "", false
		}
	}
	return rest[:dot], strings.HasSuffix(rest[:dot], ".json")
}

// sweepStagedRecords asks cas.Sweep to remove the staged replacements killed
// writers left in one record folder, for each record with a staged file older
// than minAge. It returns the records swept and how many files went. A record
// whose lock stays held past recordLockWait is skipped: cas.Sweep waits for
// the lock without a deadline, and a pass must end with the runtime.
// With dropLocks, the lock file cas.Sweep leaves beside a record that does not
// exist goes too; only folders whose every writer is this module's Go CAS
// writer pass it, since an unlinked lock relies on that writer's re-check.
func sweepStagedRecords(ctx context.Context, folder string, now time.Time, minAge time.Duration, dropLocks bool) (map[string]int, error) {
	entries, err := plainRecordEntries(folder)
	if err != nil {
		return nil, err
	}
	targets := map[string]bool{}
	for _, entry := range entries {
		target, ok := stagedTarget(entry.Name())
		if !ok {
			continue
		}
		info, err := entry.Info()
		if err != nil || now.Sub(info.ModTime()) < max(minAge, stagedSweepAge) {
			continue
		}
		targets[target] = true
	}
	swept := map[string]int{}
	var problems []error
	for target := range targets {
		if err := ctx.Err(); err != nil {
			return swept, err
		}
		path := filepath.Join(folder, target)
		release, held, err := lockRecord(ctx, path)
		if err != nil || held {
			if err != nil {
				problems = append(problems, err)
			}
			continue
		}
		release()
		gone, err := cas.Sweep(path)
		if err != nil {
			problems = append(problems, err)
		}
		if gone > 0 {
			swept[target] = gone
		}
		if dropLocks {
			if _, err := removeStaleLock(ctx, path); err != nil {
				problems = append(problems, err)
			}
		}
	}
	return swept, errors.Join(problems...)
}
