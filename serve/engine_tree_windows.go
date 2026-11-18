//go:build windows

package main

import (
	"errors"
	"fmt"
	"path/filepath"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	identity "github.com/openabstractions/abstraction-identity"
)

// engineTree names the running processes of an installed engine's tree by
// process id and creation time: each process whose image is program, and
// every process started by a member after that member started. The creation
// time keeps a reused process id out (identity TreeContains).
func engineTree(program string) (map[int]time.Time, error) {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, fmt.Errorf("process snapshot: %w", err)
	}
	defer windows.CloseHandle(snapshot)
	type row struct {
		pid, parent int
	}
	var rows []row
	entry := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err = windows.Process32First(snapshot, &entry); err == nil; err = windows.Process32Next(snapshot, &entry) {
		rows = append(rows, row{int(entry.ProcessID), int(entry.ParentProcessID)})
	}
	if !errors.Is(err, windows.ERROR_NO_MORE_FILES) {
		return nil, fmt.Errorf("process snapshot: %w", err)
	}
	want := filepath.Clean(program)
	tree := map[int]time.Time{}
	started := map[int]time.Time{}
	for _, r := range rows {
		image, created, err := processImageAndStart(r.pid)
		if err != nil {
			continue
		}
		started[r.pid] = created
		if identity.SamePathName(filepath.Clean(image), want) {
			tree[r.pid] = created
		}
	}
	for grown := true; grown; {
		grown = false
		for _, r := range rows {
			if _, in := tree[r.pid]; in {
				continue
			}
			parentStart, parentIn := tree[r.parent]
			created, known := started[r.pid]
			if parentIn && known && !identity.CreatedAfter(identity.Process{PID: r.parent, StartTime: parentStart}, identity.Process{PID: r.pid, StartTime: created}) {
				tree[r.pid] = created
				grown = true
			}
		}
	}
	return tree, nil
}

// processImageAndStart reads a process's image path and its creation time in
// the form a supervised job records it, time.Unix(0, FILETIME nanoseconds).
func processImageAndStart(pid int) (string, time.Time, error) {
	if pid <= 0 {
		return "", time.Time{}, errors.New("no process")
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return "", time.Time{}, err
	}
	defer windows.CloseHandle(h)
	buf := make([]uint16, windows.MAX_LONG_PATH)
	size := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &size); err != nil {
		return "", time.Time{}, err
	}
	var creation, exited, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(h, &creation, &exited, &kernel, &user); err != nil {
		return "", time.Time{}, err
	}
	return windows.UTF16ToString(buf[:size]), time.Unix(0, creation.Nanoseconds()), nil
}
