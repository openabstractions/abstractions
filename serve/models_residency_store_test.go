package main

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/openabstractions/abstraction-provider-kit/go/modelplace"
)

// A runtime with its own state folder tells the standing model residency
// its model store, so the span records residencyd writes land in that
// runtime's store and never in the per-user default.
func TestTheStandingResidencyKeepsItsSpansInTheRuntimesStore(t *testing.T) {
	state := t.TempDir()
	p, err := openProvidersWith(state, false, func(error) {}, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	want := modelplace.ModelStoreIn(state)
	if p.modelStore != want {
		t.Fatalf("the runtime's model store = %q, want %q", p.modelStore, want)
	}
	tools := t.TempDir()
	settings := hostSettings{program: filepath.Join(tools, "modelhostd.exe"), modelStore: p.modelStore}
	args := residencyArguments(settings, filepath.Join(state, "residency"), nil)
	at := slices.Index(args, argModelStore)
	if at < 0 || at+1 >= len(args) || args[at+1] != want {
		t.Fatalf("residencyd's serve line %q names no model store %q", args, want)
	}
}
