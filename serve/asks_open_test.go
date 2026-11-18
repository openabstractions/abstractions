package main

import (
	"testing"
)

// composeOpenAsks composes the asks as the start does and compares the
// Book with a rights state of one fixed epoch, as the start does once the
// rights are configured.
func composeOpenAsks(t testing.TB, options runtimeFlags, r *runtimeRights, report func(error)) (*runtimeAsks, error) {
	t.Helper()
	a, err := composeAsks(options, r, report)
	if err != nil || a == nil || a.book == nil {
		return a, err
	}
	if _, err := a.book.OpenAfterRights(t.Context(), func() (string, error) { return "test-epoch", nil }, func(string) (bool, error) { return true, nil }); err != nil {
		t.Fatal(err)
	}
	a.opening.closed.Store(nil)
	a.opening.end()
	return a, nil
}
