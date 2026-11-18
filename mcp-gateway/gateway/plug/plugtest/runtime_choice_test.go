package plugtest

import "testing"

// TestRuntimeVariableIsForTestBinariesOnly: outside a Go test binary the
// variable selects nothing; the plug keeps the installed runtime.
func TestRuntimeVariableIsForTestBinariesOnly(t *testing.T) {
	if testBinaryOnly(false) == nil {
		t.Fatal("a shipped plug took its runtime from " + RuntimeVariable)
	}
	if err := testBinaryOnly(true); err != nil {
		t.Fatal(err)
	}
}
