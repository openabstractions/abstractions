// Package readmit publishes the helper's re-admission backoff: a helper
// that lost its runtime lease retries its admission with a delay that grows
// to MaxDelay, and also at once on the runtime's generation signal.
package readmit

import "time"

// MaxDelay is the longest wait between two re-admission attempts of a
// helper. A runtime that waits for a helper to come back reads it as the
// helper's bound: a live helper has tried again within it.
const MaxDelay = 30 * time.Second
