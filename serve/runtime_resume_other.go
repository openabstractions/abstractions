//go:build !linux && !darwin

package main

import "context"

// followResume follows no resume. On Windows Go's monotonic clock counts
// sleep, so the decision policy's timer fires at resume for an expiry that
// passed meanwhile.
func followResume(ctx context.Context, resumed func()) func() { return func() {} }
