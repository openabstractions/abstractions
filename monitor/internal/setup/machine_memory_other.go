//go:build !windows

package setup

// readMachineMemory is 0 here: an unread memory size fits every engine.
func readMachineMemory() int64 { return 0 }
