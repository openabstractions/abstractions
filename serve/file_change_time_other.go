//go:build !windows && !linux && !darwin

package main

import (
	"errors"
	"os"
	"time"
)

// fileChangeTime has no source on this platform; no moved helper is proven.
func fileChangeTime(*os.File) (time.Time, error) {
	return time.Time{}, errors.New("no status-change time on this platform")
}
