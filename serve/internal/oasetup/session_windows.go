package oasetup

import (
	"errors"

	"sync/atomic"

	"golang.org/x/sys/windows"
)

const (
	WmQueryEndSession      = 0x0011
	WmEndSession           = 0x0016
	WmClose                = 0x0010
	WmDestroy              = 0x0002
	WmDisposeSessionWindow = 0x8001
)

var (
	User32                    = windows.NewLazySystemDLL("user32.dll")
	GetModuleHandle           = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetModuleHandleW")
	RegisterWindowClass       = User32.NewProc("RegisterClassExW")
	UnregisterWindowClass     = User32.NewProc("UnregisterClassW")
	CreateWindow              = User32.NewProc("CreateWindowExW")
	DefaultWindowProc         = User32.NewProc("DefWindowProcW")
	DestroyWindow             = User32.NewProc("DestroyWindow")
	GetMessage                = User32.NewProc("GetMessageW")
	DispatchMessage           = User32.NewProc("DispatchMessageW")
	PostMessage               = User32.NewProc("PostMessageW")
	PostQuitMessage           = User32.NewProc("PostQuitMessage")
	WindowSequence            atomic.Uint64
	ErrSessionShutdownTimeout = errors.New("session shutdown exceeded its waiting budget")
)
