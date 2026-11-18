//go:build windows && !oa_identitytest

package main

import "testing"

// developerMachineForTest needs the identity test hooks: without the
// oa_identitytest tag the test skips with the reason.
func developerMachineForTest(t *testing.T) {
	t.Helper()
	t.Skip("a developer machine's unsigned runtime needs the identity test hooks (-tags oa_identitytest)")
}

func keepDeclaredOpenCodeFixture(t *testing.T, _ runtimeFlags, _ *applicationsHost, _, _ string) {
	t.Helper()
	developerMachineForTest(t)
}
