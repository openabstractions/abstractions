package main

import (
	"golang.org/x/sys/unix"
)

// diskOf names the volume that holds dir by where it is mounted, as Disk
// Utility and Finder show it.
func diskOf(dir string) string {
	var fs unix.Statfs_t
	if err := unix.Statfs(dir, &fs); err != nil {
		return "the disk that holds " + dir
	}
	return "the volume mounted at " + unix.ByteSliceToString(fs.Mntonname[:])
}
