package plug

import "syscall"

// processRuns reports whether the process pid has not exited.
func processRuns(pid int) bool {
	const queryLimited = 0x1000
	const stillActive = 259
	h, err := syscall.OpenProcess(queryLimited, false, uint32(pid))
	if err != nil {
		return false
	}
	defer syscall.CloseHandle(h)
	var code uint32
	if err := syscall.GetExitCodeProcess(h, &code); err != nil {
		return true
	}
	return code == stillActive
}
