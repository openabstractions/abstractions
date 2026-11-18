package main

import (
	"testing"

	rights "github.com/openabstractions/abstraction-rights/go"
)

// closePolicyAtCleanup closes a decision policy the test loaded when the test
// ends. The policy keeps a native hold on its folder for its life; inside a
// synctest bubble the hold's thread must end before the bubble does, and the
// inner t runs its cleanups in the bubble. Close may run twice.
func closePolicyAtCleanup(t testing.TB, policy *rights.DecisionPolicy) {
	t.Helper()
	t.Cleanup(func() {
		if policy != nil {
			policy.Close()
		}
	})
}

// closeRightsAtCleanup is closePolicyAtCleanup for the runtime rights a test
// composed: the policy they hold when the test ends.
func closeRightsAtCleanup(t testing.TB, r *runtimeRights) {
	t.Helper()
	t.Cleanup(func() {
		if r != nil && r.policy != nil {
			r.policy.Close()
		}
	})
}
