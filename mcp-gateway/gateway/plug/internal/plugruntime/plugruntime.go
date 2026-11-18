// Package plugruntime holds the one function a plug process takes its
// OpenAbstractions runtime from.
package plugruntime

import facade "github.com/openabstractions/abstraction-facade/go/client"

// Machine returns the runtime the plug talks to. A shipped plug finds the
// installed runtime; plugtest.Main replaces it in a test binary with a
// verified isolated runtime before the plug starts.
var Machine = facade.Discover
