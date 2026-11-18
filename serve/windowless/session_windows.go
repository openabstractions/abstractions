package main

import (
	"fmt"
	"os"
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The host command is the one command Restart Manager restarts. The console
// runtime it starts gets no window of its own and leaves restart registration
// to this stub, so a restart starts the stub again and opens no console.
var hostArguments = []string{"serve", "supervisor"}

const (
	restartNoCrash  = 0x1
	restartNoHang   = 0x2
	restartNoReboot = 0x8
	// restartFlags restarts the host only after an update ended it.
	restartFlags = restartNoCrash | restartNoHang | restartNoReboot

	wmQueryEndSession = 0x0011
	wmEndSession      = 0x0016
)

var (
	kernel32                   = windows.NewLazySystemDLL("kernel32.dll")
	user32                     = windows.NewLazySystemDLL("user32.dll")
	registerApplicationRestart = kernel32.NewProc("RegisterApplicationRestart")
	getModuleHandle            = kernel32.NewProc("GetModuleHandleW")
	registerClass              = user32.NewProc("RegisterClassExW")
	createWindow               = user32.NewProc("CreateWindowExW")
	defaultWindowProc          = user32.NewProc("DefWindowProcW")
	getMessage                 = user32.NewProc("GetMessageW")
	dispatchMessage            = user32.NewProc("DispatchMessageW")
)

func isHost(args []string) bool {
	return len(args) == len(hostArguments) && args[0] == hostArguments[0] && args[1] == hostArguments[1]
}

// registerRestart records the host command for Restart Manager. Windows
// appends it to this stub's own image path.
func registerRestart() error {
	line, err := windows.UTF16PtrFromString(hostArguments[0] + " " + hostArguments[1])
	if err != nil {
		return err
	}
	if err := registerApplicationRestart.Find(); err != nil {
		return err
	}
	hr, _, _ := registerApplicationRestart.Call(uintptr(unsafe.Pointer(line)), restartFlags)
	if hr != 0 {
		return fmt.Errorf("RegisterApplicationRestart: HRESULT %#x", uint32(hr))
	}
	return nil
}

type windowClass struct {
	Size, Style                        uint32
	Proc                               uintptr
	ClassExtra, WindowExtra            int32
	Instance, Icon, Cursor, Background uintptr
	Menu, Name                         *uint16
	SmallIcon                          uintptr
}

type windowMessage struct {
	Window         uintptr
	Message        uint32
	WParam, LParam uintptr
	Time           uint32
	X, Y           int32
	Private        uint32
}

// holdSessionWindow gives the stub a hidden top-level window. Restart Manager
// shuts down only a process with a window, or by force. The window agrees to
// end the session and, when it ends, waits for the runtime's own drain; the
// runtime's supervisor receives the same notice through its own window.
func holdSessionWindow(done <-chan struct{}) error {
	ready := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		name, err := windows.UTF16PtrFromString(fmt.Sprintf("OpenAbstractionsStub-%d", os.Getpid()))
		if err != nil {
			ready <- err
			return
		}
		instance, _, err := getModuleHandle.Call(0)
		if instance == 0 {
			ready <- err
			return
		}
		callback := syscall.NewCallback(func(hwnd uintptr, message uint32, wp, lp uintptr) uintptr {
			switch message {
			case wmQueryEndSession:
				return 1
			case wmEndSession:
				if wp != 0 {
					// Windows bounds a session end's wait itself.
					<-done
				}
				return 0
			}
			result, _, _ := defaultWindowProc.Call(hwnd, uintptr(message), wp, lp)
			return result
		})
		class := windowClass{Proc: callback, Instance: instance, Name: name}
		class.Size = uint32(unsafe.Sizeof(class))
		if result, _, err := registerClass.Call(uintptr(unsafe.Pointer(&class))); result == 0 {
			ready <- fmt.Errorf("register session window: %w", err)
			return
		}
		hwnd, _, err := createWindow.Call(0, uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(name)), 0, 0, 0, 0, 0, 0, 0, instance, 0)
		if hwnd == 0 {
			ready <- fmt.Errorf("create session window: %w", err)
			return
		}
		ready <- nil
		var message windowMessage
		for {
			result, _, _ := getMessage.Call(uintptr(unsafe.Pointer(&message)), 0, 0, 0)
			if int32(result) <= 0 {
				return
			}
			dispatchMessage.Call(uintptr(unsafe.Pointer(&message)))
		}
	}()
	return <-ready
}
