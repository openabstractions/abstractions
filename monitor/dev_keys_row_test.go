package main

import (
	"strings"
	"testing"

	identity "github.com/openabstractions/abstraction-identity"
)

// About shows the number of trusted development keys while any is listed,
// and no row while none is.
func TestAboutShowsDevelopmentKeys(t *testing.T) {
	saved := readDevTrust
	t.Cleanup(func() { readDevTrust = saved })
	readDevTrust = func(string) ([]identity.DevKey, error) { return []identity.DevKey{{}, {}}, nil }
	if row := devKeysRow(); !strings.Contains(row, "Development keys") || !strings.Contains(row, ">2<") {
		t.Fatalf("two keys: %q", row)
	}
	readDevTrust = func(string) ([]identity.DevKey, error) { return nil, nil }
	if row := devKeysRow(); row != "" {
		t.Fatalf("no keys: %q", row)
	}
}
