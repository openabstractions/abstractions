package main

import "testing"

// The second line names the trust check's own cause, and the standard
// sentence when the check named none.
func TestRuntimeMismatchCauseNamesTheTrustChecksCause(t *testing.T) {
	const standard = "the connected server did not match the program, account or process this command expects"
	for detail, want := range map[string]string{
		"listen: connected server is not trusted: server program mismatch": "server program mismatch",
		"listen: connected server is not trusted":                          standard,
		"service resolution: runtime_unavailable: at the explicit endpoint xpc:x: listen: connected server is not trusted. No runtime answered at that endpoint.": standard,
	} {
		got, ok := runtimeMismatchCause(detail)
		if !ok || got != want {
			t.Errorf("%q: cause %q %v, want %q", detail, got, ok, want)
		}
	}
}
