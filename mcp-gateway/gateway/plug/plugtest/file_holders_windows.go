package plugtest

import (
	"fmt"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	restartManager       = windows.NewLazySystemDLL("rstrtmgr.dll")
	rmStartSession       = restartManager.NewProc("RmStartSession")
	rmEndSession         = restartManager.NewProc("RmEndSession")
	rmRegisterResources  = restartManager.NewProc("RmRegisterResources")
	rmGetList            = restartManager.NewProc("RmGetList")
	rmErrorMoreData      = uintptr(windows.ERROR_MORE_DATA)
	rmProcessInfoEntries = 16
)

// rmProcessInfo is RM_PROCESS_INFO.
type rmProcessInfo struct {
	PID         uint32
	Started     windows.Filetime
	AppName     [256]uint16
	ServiceName [64]uint16
	AppType     uint32
	AppStatus   uint32
	TSSessionID uint32
	Restartable int32
}

// fileHolders names the processes Restart Manager reports holding file:
// PID, program and start time.
func fileHolders(file string) string {
	var session uint32
	var key [33]uint16
	if code, _, _ := rmStartSession.Call(uintptr(unsafe.Pointer(&session)), 0, uintptr(unsafe.Pointer(&key[0]))); code != 0 {
		return fmt.Sprintf("Restart Manager did not start (%d)", code)
	}
	defer rmEndSession.Call(uintptr(session))
	name, err := windows.UTF16PtrFromString(file)
	if err != nil {
		return err.Error()
	}
	names := []*uint16{name}
	if code, _, _ := rmRegisterResources.Call(uintptr(session), 1, uintptr(unsafe.Pointer(&names[0])), 0, 0, 0, 0); code != 0 {
		return fmt.Sprintf("Restart Manager did not register the file (%d)", code)
	}
	infos := make([]rmProcessInfo, rmProcessInfoEntries)
	var needed, reasons uint32
	count := uint32(len(infos))
	code, _, _ := rmGetList.Call(uintptr(session), uintptr(unsafe.Pointer(&needed)), uintptr(unsafe.Pointer(&count)), uintptr(unsafe.Pointer(&infos[0])), uintptr(unsafe.Pointer(&reasons)))
	if code != 0 && code != rmErrorMoreData {
		return fmt.Sprintf("Restart Manager listed nothing (%d)", code)
	}
	if count == 0 {
		return "no holder listed"
	}
	var out []string
	for _, p := range infos[:min(count, uint32(len(infos)))] {
		program := ""
		if h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, p.PID); err == nil {
			buf := make([]uint16, windows.MAX_LONG_PATH)
			size := uint32(len(buf))
			if windows.QueryFullProcessImageName(h, 0, &buf[0], &size) == nil {
				program = windows.UTF16ToString(buf[:size])
			}
			windows.CloseHandle(h)
		}
		out = append(out, fmt.Sprintf("pid %d %q (%s, started %d)", p.PID, program, windows.UTF16ToString(p.AppName[:]), p.Started.Nanoseconds()))
	}
	return strings.Join(out, "; ")
}
