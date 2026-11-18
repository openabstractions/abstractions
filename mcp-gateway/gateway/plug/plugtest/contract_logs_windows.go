package plugtest

import (
	"io"
	"os"
	"syscall"
	"time"
	"unsafe"

	"github.com/openabstractions/abstraction-identity/fileid"
	"golang.org/x/sys/windows"
)

// readShared reads name while another process holds it open for writing,
// renaming or deletion, as the runtime's log writer does.
func readShared(name string) ([]byte, error) {
	path, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	h, err := syscall.CreateFile(path, syscall.GENERIC_READ, syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE, nil, syscall.OPEN_EXISTING, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(h), name)
	defer f.Close()
	return io.ReadAll(f)
}

// ownedProcesses is the image of each running process whose program lies
// under dir, by PID. A process this account cannot query is another's.
func ownedProcesses(dir string) map[int]string {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil
	}
	defer windows.CloseHandle(snapshot)
	owned := map[int]string{}
	entry := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err = windows.Process32First(snapshot, &entry); err == nil; err = windows.Process32Next(snapshot, &entry) {
		h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, entry.ProcessID)
		if err != nil {
			continue
		}
		buf := make([]uint16, 1024)
		size := uint32(len(buf))
		err = windows.QueryFullProcessImageName(h, 0, &buf[0], &size)
		_ = windows.CloseHandle(h)
		if err != nil {
			continue
		}
		image := windows.UTF16ToString(buf[:size])
		if inside, err := fileid.Within(image, dir); err == nil && inside && int(entry.ProcessID) != os.Getpid() {
			owned[int(entry.ProcessID)] = image
		}
	}
	return owned
}

var queryFullProcessImageName = windows.NewLazySystemDLL("kernel32.dll").NewProc("QueryFullProcessImageNameW")

// endOwnedProcess ends pid when its program lies under dir, the run's own
// folder; a PID now naming any other program is left alone. It reports
// whether the process was the run's, whether it was still running, and
// whether it has ended within wait.
func endOwnedProcess(pid int, dir string, wait time.Duration) (owned, running, ended bool) {
	const queryLimited, synchronize = 0x1000, 0x00100000
	h, err := syscall.OpenProcess(queryLimited|synchronize|syscall.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		return false, false, false
	}
	defer syscall.CloseHandle(h)
	buf := make([]uint16, 1024)
	size := uint32(len(buf))
	if ok, _, _ := queryFullProcessImageName.Call(uintptr(h), 0, uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size))); ok == 0 {
		return false, false, false
	}
	image := syscall.UTF16ToString(buf[:size])
	// The program lies under the run's folder by file identity, 8.3 names included.
	if inside, err := fileid.Within(image, dir); err != nil || !inside {
		return false, false, false
	}
	if event, _ := syscall.WaitForSingleObject(h, 0); event == syscall.WAIT_OBJECT_0 {
		return true, false, true
	}
	_ = syscall.TerminateProcess(h, 1)
	event, _ := syscall.WaitForSingleObject(h, uint32(max(wait.Milliseconds(), 0)))
	return true, true, event == syscall.WAIT_OBJECT_0
}
