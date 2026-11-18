//go:build windows

package main

import (
	"os"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// fileChangeTime is the ChangeTime of FILE_BASIC_INFO for f's handle: the
// time the file was last written or had its metadata changed. Windows
// Installer restores a packaged file's creation and write times; its change
// time is the time it was placed.
func fileChangeTime(f *os.File) (time.Time, error) {
	var basic struct {
		CreationTime, LastAccessTime, LastWriteTime, ChangeTime int64
		FileAttributes                                          uint32
		_                                                       uint32
	}
	if err := windows.GetFileInformationByHandleEx(windows.Handle(f.Fd()), windows.FileBasicInfo,
		(*byte)(unsafe.Pointer(&basic)), uint32(unsafe.Sizeof(basic))); err != nil {
		return time.Time{}, err
	}
	ft := windows.Filetime{LowDateTime: uint32(basic.ChangeTime), HighDateTime: uint32(basic.ChangeTime >> 32)}
	return time.Unix(0, ft.Nanoseconds()), nil
}
