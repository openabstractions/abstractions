package releases

import (
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"strings"
	"unsafe"

	"github.com/openabstractions/abstraction-identity/fileid"
	"golang.org/x/sys/windows"
)

// placedCopyRunning reports whether a process runs the file at path,
// compared by file identity. A process of the same image name whose program
// file cannot be read counts as running it.
func placedCopyRunning(ctx context.Context, path string) (bool, error) {
	held, err := fileid.Resolve(ctx, fileid.Self, path, fileid.Options{Links: fileid.RefuseLinks})
	if err != nil {
		return false, err
	}
	image := filepath.Base(path)
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return false, err
	}
	defer windows.CloseHandle(snapshot)
	entry := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err = windows.Process32First(snapshot, &entry); err == nil; err = windows.Process32Next(snapshot, &entry) {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		if !strings.EqualFold(windows.UTF16ToString(entry.ExeFile[:]), image) {
			continue
		}
		program, ok := processProgram(entry.ProcessID)
		if !ok {
			return true, nil
		}
		running, err := fileid.Resolve(ctx, fileid.Self, program, fileid.Options{Links: fileid.RefuseLinks})
		if err != nil || running.Key() == held.Key() {
			return true, nil
		}
	}
	if !errors.Is(err, windows.ERROR_NO_MORE_FILES) {
		return false, err
	}
	return false, nil
}

// processProgram is the full path of the program process pid runs.
func processProgram(pid uint32) (string, bool) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return "", false
	}
	defer windows.CloseHandle(h)
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n := uint32(len(buf))
	if windows.QueryFullProcessImageName(h, 0, &buf[0], &n) != nil {
		return "", false
	}
	return windows.UTF16ToString(buf[:n]), true
}

// CopyExits reports whether a process runs the file at path, compared by
// file identity, and when one does, a channel closed once every such process
// has ended. A process whose program cannot be read, or that cannot be
// waited on, counts as running it, and exited is then nil: the caller learns
// of its end at its next own check. No process runs a file that is gone.
func CopyExits(ctx context.Context, path string) (exited <-chan struct{}, running bool, err error) {
	held, err := fileid.Resolve(ctx, fileid.Self, path, fileid.Options{Links: fileid.RefuseLinks})
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	image := filepath.Base(path)
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, false, err
	}
	defer windows.CloseHandle(snapshot)
	var handles []windows.Handle
	release := func() {
		for _, h := range handles {
			_ = windows.CloseHandle(h)
		}
	}
	unknown := false
	entry := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err = windows.Process32First(snapshot, &entry); err == nil; err = windows.Process32Next(snapshot, &entry) {
		if ctx.Err() != nil {
			release()
			return nil, false, ctx.Err()
		}
		if !strings.EqualFold(windows.UTF16ToString(entry.ExeFile[:]), image) {
			continue
		}
		program, ok := processProgram(entry.ProcessID)
		if !ok {
			unknown = true
			continue
		}
		runs, rerr := fileid.Resolve(ctx, fileid.Self, program, fileid.Options{Links: fileid.RefuseLinks})
		if rerr != nil {
			unknown = true
			continue
		}
		if runs.Key() != held.Key() {
			continue
		}
		h, oerr := windows.OpenProcess(windows.SYNCHRONIZE, false, entry.ProcessID)
		if oerr != nil {
			unknown = true
			continue
		}
		handles = append(handles, h)
	}
	if !errors.Is(err, windows.ERROR_NO_MORE_FILES) {
		release()
		return nil, false, err
	}
	if unknown || len(handles) > 64 {
		release()
		return nil, true, nil
	}
	if len(handles) == 0 {
		return nil, false, nil
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer release()
		_, _ = windows.WaitForMultipleObjects(handles, true, windows.INFINITE)
	}()
	return done, true, nil
}
