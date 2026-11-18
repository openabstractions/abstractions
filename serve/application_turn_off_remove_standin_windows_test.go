package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// connectionRemoveStandIn is an installed integration image run with
// --oa-connection-remove. The file "mode" beside it says what it does:
// "ok" writes "removed" and ends with 0, "fail" writes a cause and more
// than 2 KiB of further lines to stderr and ends with 1, "hang" writes its process id and never ends.
func connectionRemoveStandIn() {
	self, err := testProgramPath()
	if err != nil {
		os.Exit(3)
	}
	dir := filepath.Dir(self)
	mode, _ := os.ReadFile(filepath.Join(dir, "mode"))
	switch strings.TrimSpace(string(mode)) {
	case "ok":
		_ = os.WriteFile(filepath.Join(dir, "removed"), []byte("removed"), 0o600)
		os.Exit(0)
	case "fail":
		os.Stderr.WriteString("the stand-in app's settings are read-only\n" + strings.Repeat("more output\n", 400))
		os.Exit(1)
	case "hang":
		_ = os.WriteFile(filepath.Join(dir, "pid"), []byte(strconv.Itoa(os.Getpid())), 0o600)
		// It runs until the removal that started it stops it at its limit.
		const untilStopped = time.Hour
		for {
			time.Sleep(untilStopped)
		}
	}
	os.Exit(3)
}
