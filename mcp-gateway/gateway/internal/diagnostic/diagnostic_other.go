//go:build !windows && !darwin

package diagnostic

// Native process birth is unavailable here; do not substitute wall-clock time.
func birth() string { return "" }

// Without a native birth a reused PID cannot be told apart; prove nothing.
func processGone(int, string) bool { return false }
