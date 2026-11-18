//go:build unix && !darwin

package main

import (
	"os"
	"path/filepath"
	"syscall"
)

// diskOf names the disk that holds dir by its mount point: the highest
// folder above dir on the same device.
func diskOf(dir string) string {
	device := func(path string) (uint64, bool) {
		info, err := os.Stat(path)
		if err != nil {
			return 0, false
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok {
			return 0, false
		}
		return uint64(stat.Dev), true
	}
	here, ok := device(dir)
	if !ok {
		return "the disk that holds " + dir
	}
	mount := filepath.Clean(dir)
	for {
		parent := filepath.Dir(mount)
		if parent == mount {
			break
		}
		if dev, ok := device(parent); !ok || dev != here {
			break
		}
		mount = parent
	}
	return "the disk mounted at " + mount
}
