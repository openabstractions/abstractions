package main

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

var procGetLocaleInfoEx = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetLocaleInfoEx")

// The LCTYPE values of the user's own regional settings, customised
// patterns included.
const (
	localeSName       = 0x5c
	localeSShortDate  = 0x1f
	localeSLongDate   = 0x20
	localeSShortTime  = 0x79
	localeSTimeFormat = 0x1003
)

// readSystemClockFormat reads the user's regional settings
// (LOCALE_NAME_USER_DEFAULT).
func readSystemClockFormat() clockFormat {
	read := func(lctype uint32) string {
		buf := make([]uint16, 256)
		n, _, _ := procGetLocaleInfoEx.Call(0, uintptr(lctype), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
		if n == 0 {
			return ""
		}
		return windows.UTF16ToString(buf[:n])
	}
	return clockFormat{Locale: read(localeSName), LongDate: read(localeSLongDate), ShortDate: read(localeSShortDate),
		ShortTime: read(localeSShortTime), LongTime: read(localeSTimeFormat)}
}
