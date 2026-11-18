// Package hostconfig changes a few members of a settings file a person owns
// and keeps every other byte of it. An integration names the file, the
// member and the value; the package reads JSON with comments and TOML,
// survives the host app writing the file at the same moment, and records
// what it added so that it can take exactly that out again.
package hostconfig

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"

	cas "github.com/openabstractions/abstraction-cas/go"
)

// Unchanged, returned by an edit, writes nothing.
var Unchanged = errors.New("hostconfig: unchanged")

// Remove, returned by an edit with the bytes the file would hold, removes
// the file while it still holds what was read. A file another program holds
// open is written with those bytes in its place.
var Remove = errors.New("hostconfig: remove the file")

// ErrShape is a file, or a member of it, whose shape the reader does not
// know. The file stays as it is.
var ErrShape = errors.New("hostconfig: the file has a shape the reader does not know")

// changeTries bounds the edits that lose to another writer of the same file
// before the change gives up for now.
const changeTries = 8

// Change applies edit to the file at path as it is when written, replacing
// it whole and at once. A missing file reads as nil. Another writer between
// the read and the replace makes edit run again on the new content. A link,
// anything other than a regular file, and a read-only file stay as they are.
// The file's mode stays.
//
// The lock and the staged copy sit in side, a folder of the integration's
// own. An empty side, or one the file system refuses, such as a folder on
// another volume, puts them beside the file.
func Change(ctx context.Context, path, side string, edit func(current []byte) ([]byte, error)) error {
	mode := os.FileMode(0o600)
	switch info, err := os.Lstat(path); {
	case err == nil && !info.Mode().IsRegular():
		slog.WarnContext(ctx, "hostconfig left a settings file unchanged: it is not a plain file", "file", path, "mode", info.Mode().String())
		return fmt.Errorf("%w: %s is not a plain file", ErrShape, path)
	case err == nil && info.Mode().Perm()&0o200 == 0:
		slog.WarnContext(ctx, "hostconfig left a settings file unchanged: it is read-only", "file", path)
		return fmt.Errorf("%s is read-only: %w", path, fs.ErrPermission)
	case err == nil:
		mode = info.Mode().Perm()
	case !errors.Is(err, fs.ErrNotExist):
		return err
	}
	if _, err := os.Stat(filepath.Dir(path)); errors.Is(err, fs.ErrNotExist) {
		// A missing folder is made only for a real write.
		next, err := edit(nil)
		if errors.Is(err, Unchanged) || errors.Is(err, Remove) {
			return nil
		}
		if err != nil {
			return err
		}
		if next == nil {
			return nil
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return err
		}
	}
	change := func(edit func([]byte) ([]byte, error)) error { return cas.Change(path, edit) }
	sweep := func() { _, _ = cas.Sweep(path) }
	if side != "" {
		placement, err := cas.NewPlacement(filepath.Dir(path), side)
		if err == nil {
			change = func(edit func([]byte) ([]byte, error)) error { return placement.Change(path, edit) }
			sweep = func() { _, _ = placement.Sweep(path) }
		} else {
			slog.InfoContext(ctx, "hostconfig writes a settings file with the lock beside it", "file", path, "error", err.Error())
		}
	}
	// A staged copy a crashed write left goes before this write.
	sweep()
	var last error
	for range changeTries {
		if err := ctx.Err(); err != nil {
			return err
		}
		var unchanged bool
		var read, remaining []byte
		err := change(func(current []byte) ([]byte, error) {
			unchanged, read, remaining = false, nil, nil
			next, err := edit(current)
			switch {
			case errors.Is(err, Unchanged):
				unchanged = true
				return current, nil
			case errors.Is(err, Remove):
				read, remaining = current, next
				beforeRemove(path)
				return nil, cas.Delete
			}
			return next, err
		})
		if unchanged && (err == nil || errors.Is(err, cas.ErrNoValue)) {
			return nil
		}
		if err != nil && remaining != nil && !errors.Is(err, cas.ErrMoved) && ctx.Err() == nil {
			// Another program holds the file open, so it cannot be removed:
			// it stays, written with what the edit left in it.
			slog.WarnContext(ctx, "hostconfig could not remove a settings file; it writes the file in place", "file", path, "error", err.Error())
			err = writeInPlace(path, read, remaining)
		}
		if err == nil {
			if runtime.GOOS != "windows" {
				_ = os.Chmod(path, mode)
			}
			return nil
		}
		if !errors.Is(err, cas.ErrMoved) {
			slog.WarnContext(ctx, "hostconfig left a settings file unchanged", "file", path, "error", err.Error())
			return err
		}
		last = err
	}
	slog.WarnContext(ctx, "hostconfig left a settings file unchanged: another writer kept changing it", "file", path)
	return last
}

// beforeRemove runs just before an edit removes the file; tests write to
// the file there.
var beforeRemove = func(string) {}

// writeInPlace writes data over the file at path while it still holds the
// bytes read, through a handle that shares the file with the program
// holding it.
func writeInPlace(path string, read, data []byte) error {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	current, err := io.ReadAll(io.LimitReader(f, int64(len(read))+1))
	if err != nil {
		return err
	}
	if !bytes.Equal(current, read) {
		return cas.ErrMoved
	}
	if _, err := f.WriteAt(data, 0); err != nil {
		return err
	}
	if err := f.Truncate(int64(len(data))); err != nil {
		return err
	}
	return f.Sync()
}
