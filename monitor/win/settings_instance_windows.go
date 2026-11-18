//go:build windows

package win

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	settingsEnumWindows  = user32.NewProc("EnumWindows")
	settingsSetProp      = user32.NewProc("SetPropW")
	settingsGetProp      = user32.NewProc("GetPropW")
	settingsWindowPID    = user32.NewProc("GetWindowThreadProcessId")
	settingsShowWindow   = user32.NewProc("ShowWindowAsync")
	settingsForeground   = user32.NewProc("SetForegroundWindow")
	settingsSendTimeout  = user32.NewProc("SendMessageTimeoutW")
	settingsIsWindow     = user32.NewProc("IsWindow")
	settingsEnumCallback = syscall.NewCallback(enumerateSettingsWindow)
)

type settingsInstance struct {
	handle   windows.Handle
	property *uint16
}

// The kernel object covers startup as well as the window lifetime. Local scopes
// it to this logon session; the SID separates accounts in the same session.
// Last-handle close (including a crash) lets the next launch become the owner.
// A non-empty page goes to a found window as a WM_COPYDATA page token, which
// that window validates before it navigates.
func claimSettingsInstance(key, page string) (*settingsInstance, bool, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, false, err
	}
	var session uint32
	if err := windows.ProcessIdToSessionId(uint32(os.Getpid()), &session); err != nil {
		return nil, false, err
	}
	name := settingsInstanceName(key, user.User.Sid)
	property := utf16(fmt.Sprintf("OpenAbstractions.Settings.%x", sha256.Sum256([]byte(key))))
	deadline := time.Now().Add(15 * time.Second)
	for {
		handle, err := windows.CreateMutex(nil, false, name)
		if err == nil {
			return &settingsInstance{handle: handle, property: property}, false, nil
		}
		if !errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
			return nil, false, err
		}
		if err := windows.CloseHandle(handle); err != nil {
			return nil, false, err
		}
		if focusSettingsWindow(property, user.User.Sid, session, page) {
			return nil, true, nil
		}
		if time.Now().After(deadline) {
			return nil, false, errors.New("the existing Panel window is still starting")
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func settingsInstanceName(key string, sid *windows.SID) *uint16 {
	return utf16(fmt.Sprintf(`Local\OpenAbstractions.Settings.%s.%x`, sid.String(), sha256.Sum256([]byte(key))))
}

func (s *settingsInstance) close() { windows.CloseHandle(s.handle) }

func (s *settingsInstance) mark(hwnd uintptr) bool {
	ok, _, _ := settingsSetProp.Call(hwnd, uintptr(unsafe.Pointer(s.property)), uintptr(os.Getpid()))
	return ok != 0
}

// Enumerate only explicitly marked settings windows. Native Ask owners and
// permission dialogs share the Panel window class and title.
func focusSettingsWindow(property *uint16, sid *windows.SID, session uint32, page string) bool {
	search := settingsWindowSearch{property: property, sid: sid, session: session, page: page}
	settingsEnumWindows.Call(settingsEnumCallback, uintptr(unsafe.Pointer(&search)))
	return search.found
}

type settingsWindowSearch struct {
	property *uint16
	sid      *windows.SID
	session  uint32
	page     string
	found    bool
}

// EnumWindows calls synchronously. The typed callback argument keeps the Go
// search pointer intact across the native callback trampoline.
func enumerateSettingsWindow(hwnd uintptr, search *settingsWindowSearch) uintptr {
	property, sid, session := search.property, search.sid, search.session
	marked, _, _ := settingsGetProp.Call(hwnd, uintptr(unsafe.Pointer(property)))
	if marked == 0 {
		return 1
	}
	var pid uint32
	settingsWindowPID.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	if uintptr(pid) != marked || !settingsSameUserSession(pid, sid, session) {
		return 1
	}
	found, legacy := settingsShowFound(requestSettingsShow(hwnd), func() bool {
		alive, _, _ := settingsIsWindow.Call(hwnd)
		return alive != 0
	})
	if !found {
		// The window closed before it took the request; the launch goes on
		// until it owns the instance and opens its own window.
		return 1
	}
	if legacy {
		minimized, _, _ := isIconic.Call(hwnd)
		if minimized != 0 {
			settingsShowWindow.Call(hwnd, 9) // SW_RESTORE
		} else {
			settingsShowWindow.Call(hwnd, 5) // SW_SHOW preserves a maximized window.
		}
	}
	// This call belongs to the newly launched foreground process. Passing a
	// message to the old process would lose the launcher's foreground rights.
	settingsForeground.Call(hwnd)
	if search.page != "" {
		sendPageHandoff(hwnd, search.page)
	}
	search.found = true
	return 0
}

func settingsSameUserSession(pid uint32, sid *windows.SID, session uint32) bool {
	var otherSession uint32
	if windows.ProcessIdToSessionId(pid, &otherSession) != nil || otherSession != session {
		return false
	}
	process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(process)
	var token windows.Token
	if windows.OpenProcessToken(process, windows.TOKEN_QUERY, &token) != nil {
		return false
	}
	defer token.Close()
	user, err := token.GetTokenUser()
	return err == nil && windows.EqualSid(sid, user.User.Sid)
}

// pageHandoffKind marks a WM_COPYDATA whose payload is a Panel page name.
const pageHandoffKind = 0x4F415047

// showHandoffKind marks a WM_COPYDATA that asks a found Panel window to show
// itself on its own UI thread.
const showHandoffKind = 0x4F415357

// requestSettingsShow asks hwnd to show itself and reports that it did. A
// window that closed, hung or predates the request answers false.
func requestSettingsShow(hwnd uintptr) bool {
	payload := []byte{1}
	cds := copyDataStruct{data: showHandoffKind, size: 1, bytes: uintptr(unsafe.Pointer(&payload[0]))}
	var result uintptr
	sent, _, _ := settingsSendTimeout.Call(hwnd, wmCopyData, 0, uintptr(unsafe.Pointer(&cds)), 0x0002, 5000, uintptr(unsafe.Pointer(&result)))
	return sent != 0 && result == 1
}

// settingsShowFound decides a found window after its show request: shown
// when it answered; still there but silent, as a hung or older window is,
// shown by the launcher as before (legacy); gone, not found.
func settingsShowFound(shown bool, alive func() bool) (found, legacy bool) {
	if shown {
		return true, false
	}
	if alive() {
		return true, true
	}
	return false, false
}

// maxPageHandoff bounds the page token a window accepts.
const maxPageHandoff = 256

const wmCopyData = 0x004A

type copyDataStruct struct {
	data  uintptr
	size  uint32
	bytes uintptr
}

// sendPageHandoff hands page to hwnd. SMTO_ABORTIFHUNG returns at once from
// a hung window, which then stays on its current page.
func sendPageHandoff(hwnd uintptr, page string) {
	payload := []byte(page)
	if len(payload) == 0 || len(payload) > maxPageHandoff {
		return
	}
	cds := copyDataStruct{data: pageHandoffKind, size: uint32(len(payload)), bytes: uintptr(unsafe.Pointer(&payload[0]))}
	var result uintptr
	settingsSendTimeout.Call(hwnd, wmCopyData, 0, uintptr(unsafe.Pointer(&cds)), 0x0002, 5000, uintptr(unsafe.Pointer(&result)))
}

// receiveCopyData copies a WM_COPYDATA payload out of the sender's message.
func receiveCopyData(lparam uintptr) (uintptr, []byte) {
	cds := (*copyDataStruct)(unsafe.Add(unsafe.Pointer(nil), lparam))
	if cds == nil || cds.size == 0 || cds.size > maxPageHandoff || cds.bytes == 0 {
		return 0, nil
	}
	return cds.data, append([]byte(nil), unsafe.Slice((*byte)(unsafe.Add(unsafe.Pointer(nil), cds.bytes)), cds.size)...)
}
