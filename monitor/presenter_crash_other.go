//go:build !windows

package main

import (
	"errors"
	"os"
	"syscall"
)

// presenterCrashLinks is the number of names the open file has.
func presenterCrashLinks(f *os.File) (int, error) {
	info, err := f.Stat()
	if err != nil {
		return 0, err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, errors.New("presenter crash output: no link count")
	}
	return int(st.Nlink), nil
}

// presenterSessionID is the session the presenter's files belong to. Only the
// Windows presenter keeps one per session; elsewhere there is session 0.
func presenterSessionID() (uint32, error) { return 0, nil }
