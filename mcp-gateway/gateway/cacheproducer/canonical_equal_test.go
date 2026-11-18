package cacheproducer

import (
	"encoding/json"
	"testing"
)

// Two native snapshots whose values do not canonicalise never compare equal;
// the comparison reports the cause instead.
func TestNativeComparisonRefusesUnreadableValues(t *testing.T) {
	broken := companionNative{Market: json.RawMessage("{"), Plugin: json.RawMessage("{"), Registry: json.RawMessage("{")}
	if same, err := sameNative(broken, broken); err == nil || same {
		t.Fatalf("sameNative on unreadable values: %v %v", same, err)
	}
	if same, err := nativeMarketEqual(broken, broken); err == nil || same {
		t.Fatalf("nativeMarketEqual on unreadable values: %v %v", same, err)
	}
	if same, err := nativeMatchesEither(broken, broken, broken); err == nil || same {
		t.Fatalf("nativeMatchesEither on unreadable values: %v %v", same, err)
	}
	read := func() (companionNative, error) { return broken, nil }
	if _, err := confirmNative(read, broken); err == nil {
		t.Fatal("confirmNative accepted an unreadable snapshot")
	}
	whole := companionNative{Market: json.RawMessage(`{"a": 1}`), Plugin: json.RawMessage(`null`)}
	if same, err := sameNative(whole, companionNative{Market: json.RawMessage(`{"a":1}`)}); err != nil || !same {
		t.Fatalf("equal snapshots: %v %v", same, err)
	}
}
