package main

import (
	"errors"

	"golang.org/x/sys/windows"
)

// lockInUse reports a delete or rename Windows refused because a process has
// the file open. Any other refusal is reported to the caller.
func lockInUse(err error) bool {
	return errors.Is(err, windows.ERROR_SHARING_VIOLATION)
}
