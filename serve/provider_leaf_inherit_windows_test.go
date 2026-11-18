package main

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

var getHandleInformation = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetHandleInformation")

// handleInheritable reports whether handle h has HANDLE_FLAG_INHERIT.
func handleInheritable(h uintptr) (bool, error) {
	var flags uint32
	if ok, _, err := getHandleInformation.Call(h, uintptr(unsafe.Pointer(&flags))); ok == 0 {
		return false, err
	}
	return flags&windows.HANDLE_FLAG_INHERIT != 0, nil
}
