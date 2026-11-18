//go:build windows

package main

import (
	"context"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// failedRegistryLockedReadBudget keeps the failing read short while the file
// lock is held throughout.
const failedRegistryLockedReadBudget = 200 * time.Millisecond

func TestFailedRegistryHoldsWithLockedDeclarationFile(t *testing.T) {
	f := newRealWithdrawFixture(t)
	files, err := filepath.Glob(filepath.Join(f.p.installation, "*.json"))
	if err != nil || len(files) == 0 {
		t.Fatal(files, err)
	}
	name, err := syscall.UTF16PtrFromString(files[0])
	if err != nil {
		t.Fatal(err)
	}
	h, err := syscall.CreateFile(name, syscall.GENERIC_READ, 0, nil, syscall.OPEN_EXISTING, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.CloseHandle(h)
	ctx, cancel := context.WithTimeout(f.ctx, failedRegistryLockedReadBudget)
	defer cancel()
	if err := f.o.refreshHostsContext(ctx, false); err == nil {
		t.Fatal("refresh succeeded with a locked declaration file")
	}
	if !f.p.hostBindings.current.Load().held {
		t.Fatal("view not held under locked declaration file")
	}
	f.reachesA(t)
}
