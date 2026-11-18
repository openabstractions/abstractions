package gateway

import (
	"testing"
	"time"
)

// testBound is the time a test may wait on a step whose speed depends on host
// load. It is a twentieth short of the test's own deadline, so the test still
// names the step it was waiting on; without a deadline (-timeout=0) it is ten
// minutes.
func testBound(t *testing.T) time.Duration {
	t.Helper()
	if end, ok := t.Deadline(); ok {
		return time.Until(end) * 19 / 20
	}
	return 10 * time.Minute
}
