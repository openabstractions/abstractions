package main

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

// The Presenter's start asks the one engine installer, once, to finish the
// wanted packages and those a waiting registration needs. A failing run, an
// offline one among them, writes a log line and is not run again in the same
// start.
func TestPresenterStartFinishesWantedPackagesOnce(t *testing.T) {
	var calls []string
	p := &servicePanel{modelHostOA: func(_ context.Context, args ...string) ([]byte, error) {
		calls = append(calls, strings.Join(args, " "))
		if slices.Contains(args, "--wanted") {
			return nil, errors.New("offline")
		}
		return []byte(`[]`), nil
	}}
	p.finishWantedPackages(t.Context())
	if len(calls) != 1 || calls[0] != "engine install --wanted --json" {
		t.Fatalf("the start's commands = %q, want engine install --wanted --json once", calls)
	}
	wanted := 0
	for _, c := range calls {
		if strings.Contains(c, "--wanted") {
			wanted++
		}
	}
	if wanted != 1 {
		t.Fatalf("the start ran engine install --wanted %d times: %q", wanted, calls)
	}
}
