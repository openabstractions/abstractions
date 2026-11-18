//go:build !windows

package plugtest

import (
	"os"
	"time"
)

// readShared reads name while another process writes it.
func readShared(name string) ([]byte, error) {
	return os.ReadFile(name)
}

// endOwnedProcess cannot prove here that pid is still the run's program, so
// it ends nothing.
func endOwnedProcess(pid int, dir string, wait time.Duration) (owned, running, ended bool) {
	return false, false, false
}

// ownedProcesses names none: a running program's file can be removed here.
func ownedProcesses(string) map[int]string { return nil }
