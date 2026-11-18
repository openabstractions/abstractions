//go:build windows

package win

import (
	"fmt"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	wtsapi32                         = windows.NewLazySystemDLL("wtsapi32.dll")
	wtsRegisterSessionNotification   = wtsapi32.NewProc("WTSRegisterSessionNotification")
	wtsUnregisterSessionNotification = wtsapi32.NewProc("WTSUnRegisterSessionNotification")
	openInputDesktop                 = user32.NewProc("OpenInputDesktop")
	getUserObjectInformation         = user32.NewProc("GetUserObjectInformationW")
	closeDesktop                     = user32.NewProc("CloseDesktop")
	setWinEventHook                  = user32.NewProc("SetWinEventHook")
	unhookWinEvent                   = user32.NewProc("UnhookWinEvent")
	desktopSwitchCallback            = syscall.NewCallback(desktopSwitched)
)

// desktopSwitchHooks maps each desktop-switch hook to its window's callback.
var desktopSwitchHooks sync.Map

const (
	wmWtsSessionChange   = 0x02B1
	notifyForThisSession = 0
	wtsSessionLock       = 0x7
	wtsSessionUnlock     = 0x8
	desktopReadObjects   = 0x0001
	uoiName              = 2
	// eventSystemDesktopSwitch is EVENT_SYSTEM_DESKTOPSWITCH. The hook is
	// out of context: Windows queues it to the hooking thread's messages.
	eventSystemDesktopSwitch = 0x0020
	winEventOutOfContext     = 0x0000
)

// WatchSessionChanges registers this window for this session's lock and
// unlock broadcasts. It fails closed: callers must not present a permission
// prompt if Windows cannot deliver lock changes.
func (w *Window) WatchSessionChanges(onChange func(locked bool)) error {
	if onChange == nil {
		return fmt.Errorf("session change callback is required")
	}
	if ok, _, err := wtsRegisterSessionNotification.Call(uintptr(w.h), notifyForThisSession); ok == 0 {
		return fmt.Errorf("register session notifications: %w", err)
	}
	w.sessionChange = onChange
	return nil
}

// WatchDesktopSwitch calls onSwitch on the window's thread each time the
// input desktop changes: to and from the secure desktop of an elevation
// prompt, the screen saver and the lock screen. InteractiveDesktop reads the
// desktop that is current after the switch. Call it on the window's thread;
// the hook ends with the window.
func (w *Window) WatchDesktopSwitch(onSwitch func()) error {
	if onSwitch == nil {
		return fmt.Errorf("desktop switch callback is required")
	}
	hook, _, err := setWinEventHook.Call(eventSystemDesktopSwitch, eventSystemDesktopSwitch, 0, desktopSwitchCallback, 0, 0, winEventOutOfContext)
	if hook == 0 {
		return fmt.Errorf("watch desktop switches: %w", err)
	}
	desktopSwitchHooks.Store(hook, onSwitch)
	w.desktopHooks = append(w.desktopHooks, hook)
	return nil
}

// desktopSwitched is the WinEventProc of every desktop-switch hook.
func desktopSwitched(hook, event, hwnd, object, child, thread, at uintptr) uintptr {
	if onSwitch, ok := desktopSwitchHooks.Load(hook); ok {
		onSwitch.(func())()
	}
	return 0
}

// unhookDesktopSwitches ends the window's desktop-switch hooks on its thread.
func (w *Window) unhookDesktopSwitches() {
	for _, hook := range w.desktopHooks {
		unhookWinEvent.Call(hook)
		desktopSwitchHooks.Delete(hook)
	}
	w.desktopHooks = nil
}

// InteractiveDesktop reports whether the input desktop is the user's normal
// unlocked desktop. Access errors and unfamiliar desktops return false.
func InteractiveDesktop() bool {
	desktop, _, _ := openInputDesktop.Call(0, 0, desktopReadObjects)
	if desktop == 0 {
		return false
	}
	defer closeDesktop.Call(desktop)

	var needed uint32
	getUserObjectInformation.Call(desktop, uoiName, 0, 0, uintptr(unsafe.Pointer(&needed)))
	if needed == 0 || needed > 4096 {
		return false
	}
	name := make([]uint16, (needed+1)/2)
	if ok, _, _ := getUserObjectInformation.Call(desktop, uoiName, uintptr(unsafe.Pointer(&name[0])), uintptr(needed), uintptr(unsafe.Pointer(&needed))); ok == 0 {
		return false
	}
	return syscall.UTF16ToString(name) == "Default"
}
