package plugtest

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

// helperStartMissing names why the runtime cannot start the plug's helper
// on this machine, which a closed chat's wake and the plug's own
// description need, or "". The runtime
// starts a helper through this account's desktop shell and starts none while
// that shell runs elevated.
func helperStartMissing() string {
	shell := windows.GetShellWindow()
	if shell == 0 {
		return ""
	}
	var pid uint32
	if _, err := windows.GetWindowThreadProcessId(shell, &pid); err != nil || pid == 0 {
		return ""
	}
	process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(process)
	var token windows.Token
	if err := windows.OpenProcessToken(process, windows.TOKEN_QUERY, &token); err != nil {
		return ""
	}
	defer token.Close()
	var elevated, size uint32
	if err := windows.GetTokenInformation(token, windows.TokenElevation, (*byte)(unsafe.Pointer(&elevated)), 4, &size); err != nil || elevated == 0 {
		return ""
	}
	return "not run: this account's desktop shell is elevated; the runtime starts no app helper while it is"
}
