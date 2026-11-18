package plug

import (
	"context"
	"errors"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"
)

// ProgramRunning reports whether a process of program runs in this logon
// session. program is an image file name, such as "editor.exe", or an
// absolute path, which a process matches by its full image path. A process
// of the same image name whose path OA cannot read counts as running, so a
// reading reports "Restart" rather than missing a running app.
func ProgramRunning(ctx context.Context, program string) (bool, error) {
	image := filepath.Base(program)
	var session uint32
	if err := windows.ProcessIdToSessionId(windows.GetCurrentProcessId(), &session); err != nil {
		return false, err
	}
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
		if !fileid.SamePathName(windows.UTF16ToString(entry.ExeFile[:]), image) {
			continue
		}
		var s uint32
		// A process whose session or path cannot be read counts as open.
		if windows.ProcessIdToSessionId(entry.ProcessID, &s) == nil && s != session {
			continue
		}
		if !filepath.IsAbs(program) || sameImage(entry.ProcessID, program) {
			return true, nil
		}
	}
	if !errors.Is(err, windows.ERROR_NO_MORE_FILES) {
		return false, err
	}
	return false, nil
}

// sameImage reports whether process pid runs program, or its path cannot be
// read.
func sameImage(pid uint32, program string) bool {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return true
	}
	defer windows.CloseHandle(h)
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n := uint32(len(buf))
	if windows.QueryFullProcessImageName(h, 0, &buf[0], &n) != nil {
		return true
	}
	return identity.SameSubjectProgram(windows.UTF16ToString(buf[:n]), program)
}
