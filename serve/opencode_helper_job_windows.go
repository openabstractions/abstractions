//go:build windows

package main

import (
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var openCodeIsProcessInJob = windows.NewLazySystemDLL("kernel32.dll").NewProc("IsProcessInJob")

// openCodeHelperJob keeps the query-only job handle from BeforeRun and
// identifies its sole initial process before that process can call OA.
type openCodeHelperJob struct {
	mu         sync.Mutex
	handle     windows.Handle
	occurrence openCodeProcessOccurrence
	program    string
}

func suspendedOpenCodeHelper(job uintptr) (*openCodeHelperJob, error) {
	h := windows.Handle(job)
	var listing struct {
		assigned, listed uint32
		pid              uintptr
	}
	var size uint32
	if err := windows.QueryInformationJobObject(h, windows.JobObjectBasicProcessIdList,
		uintptr(unsafe.Pointer(&listing)), uint32(unsafe.Sizeof(listing)), &size); err != nil ||
		listing.assigned != 1 || listing.listed != 1 || listing.pid == 0 || listing.pid > uintptr(^uint32(0)) {
		return nil, errPresenceCallerRefused
	}
	pid := int(listing.pid)
	p, created, err := openCodeHelperMember(h, pid)
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(p)
	var path [32768]uint16
	n := uint32(len(path))
	if err := windows.QueryFullProcessImageName(p, 0, &path[0], &n); err != nil {
		return nil, err
	}
	return &openCodeHelperJob{handle: h, occurrence: openCodeProcessOccurrence{pid, created},
		program: windows.UTF16ToString(path[:n])}, nil
}

func openCodeHelperMember(job windows.Handle, pid int) (windows.Handle, int64, error) {
	p, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		return 0, 0, err
	}
	var inJob uint32
	ok, _, _ := openCodeIsProcessInJob.Call(uintptr(p), uintptr(job), uintptr(unsafe.Pointer(&inJob)))
	state, waitErr := windows.WaitForSingleObject(p, 0)
	var created, exited, kernel, user windows.Filetime
	if ok == 0 || inJob == 0 || waitErr != nil || state != uint32(windows.WAIT_TIMEOUT) ||
		windows.GetProcessTimes(p, &created, &exited, &kernel, &user) != nil {
		windows.CloseHandle(p)
		return 0, 0, errPresenceCallerRefused
	}
	return p, created.Nanoseconds(), nil
}

func (j *openCodeHelperJob) contains(pid int, started time.Time) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.handle == 0 || j.occurrence != (openCodeProcessOccurrence{pid, started.UnixNano()}) {
		return false
	}
	p, created, err := openCodeHelperMember(j.handle, pid)
	if err != nil {
		return false
	}
	windows.CloseHandle(p)
	return created == j.occurrence.started
}

func (j *openCodeHelperJob) close() {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.handle != 0 {
		windows.CloseHandle(j.handle)
		j.handle = 0
	}
}
