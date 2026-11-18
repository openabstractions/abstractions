package main

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

// processStartedBySystem reports whether the system recorded itself as
// pid's parent: pid is in the process snapshot and its parent id is 0 or 4.
// A pid whose recorded parent is another process, which may have ended
// since, or a pid not in the snapshot answers false.
func processStartedBySystem(pid int) bool {
	parent, ok := processParentID(pid)
	return ok && (parent == 0 || parent == 4)
}

// processParentID is the parent process id the system recorded for pid
// when it was created; ok is false when pid is not in the process snapshot.
func processParentID(pid int) (parent int, ok bool) {
	if pid <= 0 {
		return 0, false
	}
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return 0, false
	}
	defer windows.CloseHandle(snapshot)
	entry := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err = windows.Process32First(snapshot, &entry); err == nil; err = windows.Process32Next(snapshot, &entry) {
		if entry.ProcessID == uint32(pid) {
			return int(entry.ParentProcessID), true
		}
	}
	return 0, false
}
