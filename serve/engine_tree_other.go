//go:build !windows

package main

import (
	"errors"
	"time"
)

// engineTree names an installed engine's processes. Modelhost starts oa-ipc
// packages on Windows alone (provider kit KIT-PK4), and the check names no
// tree elsewhere.
func engineTree(string) (map[int]time.Time, error) {
	return nil, errors.New("the engine's process tree is read on Windows, where modelhost starts oa-ipc packages")
}
