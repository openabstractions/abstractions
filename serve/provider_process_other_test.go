//go:build !windows

package main

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestStoppingProviderChildEndsItsProcessGroup(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "child.pid")
	script := "sleep 60 & echo $! > " + strconv.Quote(pidFile) + "; wait"
	child, err := startProviderChild("/bin/sh", []string{"-c", script}, os.Environ(), nil, nil, &crashLaunch{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	deadline := testWaitDeadline(t)
	var nested int
	for {
		raw, err := os.ReadFile(pidFile)
		if err == nil {
			nested, err = strconv.Atoi(strings.TrimSpace(string(raw)))
			if err == nil && nested > 0 {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("the child did not start its own child")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := child.Stop(); err != nil {
		t.Fatal(err)
	}
	if _, err := child.Wait(); err != nil {
		t.Fatal(err)
	}
	deadline = testWaitDeadline(t)
	for {
		err := syscall.Kill(nested, 0)
		if errors.Is(err, syscall.ESRCH) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the child process %d survived its provider's stop", nested)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
