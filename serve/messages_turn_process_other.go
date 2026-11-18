//go:build !windows

package main

import (
	"context"
	"errors"
	"time"
)

// awaitProcessEnd has no handle to wait on here; the progress loop's own
// retries find the process's end.
func awaitProcessEnd(context.Context, int, time.Time) (<-chan struct{}, error) {
	return nil, errors.New("messages: waiting on a process is not supported here")
}
