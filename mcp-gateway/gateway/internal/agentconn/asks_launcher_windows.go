//go:build windows

package agentconn

import (
	"log"
	"sync"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
	"golang.org/x/sys/windows"
)

// launcherHeld opens the process that started this connector at start and
// keeps the handle for the process's life
// (RULING-2026-11-28-asks-answering-over-mcp, item 1). While it is open the
// launcher's process id names no other process when the runtime reads its
// own snapshot. It reports a launcher created before this process that still
// ran when it was opened; without one, answering stays unlisted and refused.
var launcherHeld = sync.OnceValue(func() bool {
	parent, err := identity.ParentProcess()
	if err != nil {
		log.Printf("asks: no launcher: %v", err)
		return false
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, uint32(parent.PID))
	if err != nil {
		log.Printf("asks: launcher unopened: %v", err)
		return false
	}
	var creation, exit, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(h, &creation, &exit, &kernel, &user); err != nil || !time.Unix(0, creation.Nanoseconds()).Equal(parent.StartTime) {
		windows.CloseHandle(h)
		log.Printf("asks: launcher changed before it was opened")
		return false
	}
	if state, err := windows.WaitForSingleObject(h, 0); err != nil || state != uint32(windows.WAIT_TIMEOUT) {
		windows.CloseHandle(h)
		log.Printf("asks: launcher exited before it was opened")
		return false
	}
	heldLauncher = h
	return true
})

// heldLauncher is the launcher's handle, open until this process exits.
var heldLauncher windows.Handle
