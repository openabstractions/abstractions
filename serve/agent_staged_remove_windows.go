//go:build windows

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"

	"golang.org/x/sys/windows"
)

// removeHeldImage deletes the file at path through the handle that read it,
// when it is a regular file with one name, no reparse point, and the bytes
// read through that handle are image's hash and size. The handle shares only
// reading, so the bytes checked are the bytes deleted.
func removeHeldImage(_ context.Context, path string, image agentUpdateImage) (bool, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return false, err
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ|windows.DELETE, windows.FILE_SHARE_READ, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return false, err
	}
	f := os.NewFile(uintptr(h), path)
	defer f.Close()
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return false, err
	}
	if info.FileAttributes&(windows.FILE_ATTRIBUTE_REPARSE_POINT|windows.FILE_ATTRIBUTE_DIRECTORY) != 0 || info.NumberOfLinks != 1 {
		return false, errors.New("a link, a folder or a file with more than one name")
	}
	sum := sha256.New()
	n, err := io.Copy(sum, io.LimitReader(f, image.Bytes+1))
	if err != nil {
		return false, err
	}
	if n != image.Bytes || hex.EncodeToString(sum.Sum(nil)) != image.Hash {
		return false, nil
	}
	remove := uint8(1)
	return true, windows.SetFileInformationByHandle(h, windows.FileDispositionInfo, &remove, 1)
}
