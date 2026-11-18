package main

import (
	"errors"
	"runtime"
	"syscall"
	"testing"
	"time"
)

// eventuallyInTest polls check until it holds or the test's wait deadline
// passes. It replaces a fixed budget where the wait has no product bound and
// a loaded machine decides how long it takes.
func eventuallyInTest(t *testing.T, what string, check func() bool) {
	t.Helper()
	began, deadline := time.Now(), testWaitDeadline(t)
	for !check() {
		if time.Now().After(deadline) {
			t.Fatalf("%s did not happen within the test's deadline (%v)", what, time.Since(began).Round(time.Millisecond))
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// startPastActivation repeats start while its answer reads activating, until
// the test's wait deadline. A native Start onto an on-demand provider waits
// for the launch at most the caller's budget less the reply margin (FAC-R8,
// INF-W11), then answers unavailable activating:<name> while the launch goes
// on. The next call finds the provider ready. A loaded machine launches a
// copied test binary slower than that wait.
func startPastActivation[T any](t *testing.T, start func() T, activating func(T) bool) T {
	t.Helper()
	deadline := testWaitDeadline(t)
	for {
		result := start()
		if !activating(result) || time.Now().After(deadline) {
			return result
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// aroundScanners runs a test's own filesystem operation on a file it just
// wrote, retrying while Windows refuses it as access denied or a sharing
// violation, until the test's wait deadline. A real-time scanner such as
// Defender opens a freshly written file for a moment. A handle the product
// kept open would fail every attempt.
func aroundScanners(t *testing.T, op func() error) error {
	t.Helper()
	deadline := testWaitDeadline(t)
	for wait := 10 * time.Millisecond; ; wait = min(2*wait, 250*time.Millisecond) {
		err := op()
		var errno syscall.Errno
		refused := runtime.GOOS == "windows" && errors.As(err, &errno) && (errno == errorAccessDenied || errno == errorSharingViolation)
		if !refused || time.Now().Add(wait).After(deadline) {
			return err
		}
		time.Sleep(wait)
	}
}

// Windows error codes ERROR_ACCESS_DENIED and ERROR_SHARING_VIOLATION, named
// here so the helper builds on every platform.
const (
	errorAccessDenied     syscall.Errno = 5
	errorSharingViolation syscall.Errno = 32
)
