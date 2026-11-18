package main

import (
	"errors"
	"testing"
)

// The watch stops the runtime at the first positive mismatch, and a failed
// or empty read of its image never stops it.
func TestRuntimeImageWatchStopsOnlyOnAMismatch(t *testing.T) {
	same := func(a, b string) bool { return a == b }
	cases := []struct {
		name    string
		current func() (string, error)
		stops   bool
	}{
		{"same file", func() (string, error) { return `C:\OA\tools\openabstractions.exe`, nil }, false},
		{"moved aside", func() (string, error) { return `C:\Config.Msi\64ae4f.rbf`, nil }, true},
		{"unreadable", func() (string, error) { return "", errors.New("access denied") }, false},
		{"empty", func() (string, error) { return "", nil }, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := runtimeImageWatch{launched: `C:\OA\tools\openabstractions.exe`, current: c.current, same: same}
			if got := w.replaced(); got != c.stops {
				t.Fatalf("replaced = %v, want %v", got, c.stops)
			}
		})
	}
	if (runtimeImageWatch{}).replaced() {
		t.Fatal("a watch without a launch path reported a mismatch")
	}
}
