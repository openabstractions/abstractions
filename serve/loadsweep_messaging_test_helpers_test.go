package main

import (
	"context"
	"errors"
	"os"
	"runtime"
	"syscall"
	"testing"
	"time"
)

// testWaitMargin is the part of a test's deadline its waits leave unused, so
// the test reports its own failure before go test panics on the deadline.
const testWaitMargin = 2 * time.Second

// testWaitDeadline is when a test stops waiting for an event it expects:
// its own deadline less testWaitMargin, or ten minutes from now, go test's
// default timeout, when the run has no deadline.
func testWaitDeadline(t *testing.T) time.Time {
	t.Helper()
	if deadline, ok := t.Deadline(); ok {
		return deadline.Add(-testWaitMargin)
	}
	return time.Now().Add(10 * time.Minute)
}

// testWait fires at testWaitDeadline. A select uses it where a fixed
// time.After bounded a wait for an expected event.
func testWait(t *testing.T) <-chan time.Time {
	t.Helper()
	return time.After(time.Until(testWaitDeadline(t)))
}

// testWaitFlag is the time until testWaitDeadline as a command's --wait
// value, for a command test that waits for an expected answer.
func testWaitFlag(t *testing.T) string {
	t.Helper()
	return max(time.Until(testWaitDeadline(t)), time.Second).Truncate(time.Second).String()
}

// testWaitContext derives from parent and ends at testWaitDeadline. A cleanup
// may use it with context.Background, since t.Context ends before cleanups
// run.
func testWaitContext(t *testing.T, parent context.Context) (context.Context, context.CancelFunc) {
	t.Helper()
	return context.WithDeadline(parent, testWaitDeadline(t))
}

// removeAroundScanners removes a file the test wrote itself, retrying while
// Windows refuses it as access denied or a sharing violation, until
// testWaitDeadline. A real-time scanner such as Defender opens a freshly
// written file for a moment, and Windows refuses the removal while it holds
// the file without delete sharing.
func removeAroundScanners(t *testing.T, path string) error {
	t.Helper()
	deadline := testWaitDeadline(t)
	for wait := 10 * time.Millisecond; ; wait = min(2*wait, 250*time.Millisecond) {
		err := os.Remove(path)
		if !scannerRefusal(err) || time.Now().Add(wait).After(deadline) {
			return err
		}
		time.Sleep(wait)
	}
}

// scannerRefusal reports a Windows access-denied or sharing-violation
// refusal: ERROR_ACCESS_DENIED maps to os.ErrPermission, and Errno 32 is
// ERROR_SHARING_VIOLATION.
func scannerRefusal(err error) bool {
	return err != nil && runtime.GOOS == "windows" && (errors.Is(err, os.ErrPermission) || errors.Is(err, syscall.Errno(32)))
}
