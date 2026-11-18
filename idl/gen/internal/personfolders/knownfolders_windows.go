//go:build windows

package personfolders

import (
	"errors"
	"fmt"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

type folderID struct {
	data1 uint32
	data2 uint16
	data3 uint16
	data4 [8]byte
}

// knownFolderIDs are the known folders that lie under a person's profile:
// LocalAppData, RoamingAppData, Desktop, Documents, Downloads, Pictures,
// Music and Videos.
var knownFolderIDs = []folderID{
	{0xF1B32785, 0x6FBA, 0x4FCF, [8]byte{0x9D, 0x55, 0x7B, 0x8E, 0x7F, 0x15, 0x70, 0x91}},
	{0x3EB685DB, 0x65F9, 0x4CF6, [8]byte{0xA0, 0x3A, 0xE3, 0xEF, 0x65, 0x72, 0x9F, 0x3D}},
	{0xB4BFCC3A, 0xDB2C, 0x424C, [8]byte{0xB0, 0x29, 0x7F, 0xE9, 0x9A, 0x87, 0xC6, 0x41}},
	{0xFDD39AD0, 0x238F, 0x46AF, [8]byte{0xAD, 0xB4, 0x6C, 0x85, 0x48, 0x03, 0x69, 0xC7}},
	{0x374DE290, 0x123F, 0x4565, [8]byte{0x91, 0x64, 0x39, 0xC4, 0x92, 0x5E, 0x46, 0x7B}},
	{0x33E28130, 0x4E1E, 0x4676, [8]byte{0x83, 0x5A, 0x98, 0x39, 0x5C, 0x3B, 0xC3, 0xBB}},
	{0x4BD8D571, 0x6D19, 0x48D3, [8]byte{0xBE, 0x97, 0x42, 0x22, 0x20, 0x08, 0x0E, 0x43}},
	{0x18989B1D, 0x99B5, 0x455B, [8]byte{0x84, 0x1C, 0xAB, 0x7C, 0x74, 0xE4, 0xDD, 0xFC}},
}

var (
	shGetKnownFolderPath = windows.NewLazySystemDLL("shell32.dll").NewProc("SHGetKnownFolderPath")
	coTaskMemFree        = windows.NewLazySystemDLL("ole32.dll").NewProc("CoTaskMemFree")
)

// knownFolder asks Windows for the path of the known folder id.
func knownFolder(id folderID) (string, error) {
	if err := shGetKnownFolderPath.Find(); err != nil {
		return "", err
	}
	var path *uint16
	r, _, _ := shGetKnownFolderPath.Call(uintptr(unsafe.Pointer(&id)), 0, 0, uintptr(unsafe.Pointer(&path)))
	if path != nil {
		defer coTaskMemFree.Call(uintptr(unsafe.Pointer(path)))
	}
	if r != 0 {
		return "", syscall.Errno(r)
	}
	return syscall.UTF16ToString(unsafe.Slice(path, 1<<15)[:wcslen(path)]), nil
}

func wcslen(p *uint16) int {
	n := 0
	for ptr := unsafe.Pointer(p); *(*uint16)(ptr) != 0; ptr = unsafe.Add(ptr, 2) {
		n++
	}
	return n
}

// lookUpKnownFolders asks for every known folder under the profile once. A
// folder that does not resolve leaves the others asked.
func lookUpKnownFolders() error {
	var failed []error
	for _, id := range knownFolderIDs {
		if _, err := knownFolder(id); err != nil {
			failed = append(failed, fmt.Errorf("known folder %08X: %w", id.data1, err))
		}
	}
	return errors.Join(failed...)
}
