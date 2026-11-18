//go:build windows

package main

import (
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var boxChatIsProcessInJob = windows.NewLazySystemDLL("kernel32.dll").NewProc("IsProcessInJob")

// boxChatHelperJob keeps the query-only job handle from BeforeRun and
// identifies its sole initial process before that process can call OA.
type boxChatHelperJob struct {
	mu         sync.Mutex
	handle     windows.Handle
	occurrence boxChatOccurrence
	program    string
}

func suspendedBoxChatHelper(job uintptr) (*boxChatHelperJob, error) {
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
	p, created, err := boxChatHelperMember(h, pid)
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(p)
	var path [32768]uint16
	n := uint32(len(path))
	if err := windows.QueryFullProcessImageName(p, 0, &path[0], &n); err != nil {
		return nil, err
	}
	return &boxChatHelperJob{handle: h, occurrence: boxChatOccurrence{pid, created},
		program: windows.UTF16ToString(path[:n])}, nil
}

func boxChatHelperMember(job windows.Handle, pid int) (windows.Handle, int64, error) {
	p, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		return 0, 0, err
	}
	var inJob uint32
	ok, _, _ := boxChatIsProcessInJob.Call(uintptr(p), uintptr(job), uintptr(unsafe.Pointer(&inJob)))
	state, waitErr := windows.WaitForSingleObject(p, 0)
	var created, exited, kernel, user windows.Filetime
	if ok == 0 || inJob == 0 || waitErr != nil || state != uint32(windows.WAIT_TIMEOUT) ||
		windows.GetProcessTimes(p, &created, &exited, &kernel, &user) != nil {
		windows.CloseHandle(p)
		return 0, 0, errPresenceCallerRefused
	}
	return p, created.Nanoseconds(), nil
}

func (j *boxChatHelperJob) contains(pid int, started time.Time) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.handle == 0 || j.occurrence != (boxChatOccurrence{pid, started.UnixNano()}) {
		return false
	}
	p, created, err := boxChatHelperMember(j.handle, pid)
	if err != nil {
		return false
	}
	windows.CloseHandle(p)
	return created == j.occurrence.started
}

func (j *boxChatHelperJob) close() {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.handle != 0 {
		windows.CloseHandle(j.handle)
		j.handle = 0
	}
}
