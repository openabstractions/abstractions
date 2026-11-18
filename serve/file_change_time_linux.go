//go:build linux

package main

import (
	"errors"
	"os"
	"syscall"
	"time"
)

// fileChangeTime is f's status-change time (st_ctime).
func fileChangeTime(f *os.File) (time.Time, error) {
	info, err := f.Stat()
	if err != nil {
		return time.Time{}, err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return time.Time{}, errors.New("no status-change time")
	}
	return time.Unix(st.Ctim.Sec, st.Ctim.Nsec), nil
}
