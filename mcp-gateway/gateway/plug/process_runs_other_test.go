//go:build !windows

package plug

import (
	"os"
	"syscall"
)

// processRuns reports whether the process pid has not exited.
func processRuns(pid int) bool {
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	defer p.Release()
	return p.Signal(syscall.Signal(0)) == nil
}
