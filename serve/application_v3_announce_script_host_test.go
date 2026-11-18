package main

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	legacy "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	identity "github.com/openabstractions/abstraction-identity"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// A shared interpreter's Announce is refused with the registration's word
// before any application is named, and no instance appears (rulings
// 2026-11-24 generated-only-3, 11; ID-I1, FAC-M18).
func TestApplicationV3AnnounceRefusesSharedInterpreter(t *testing.T) {
	name := "python"
	if runtime.GOOS == "windows" {
		name = "python.exe"
	}
	program := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(program, []byte("stand-in interpreter"), 0o700); err != nil {
		t.Fatal(err)
	}
	if !identity.SharedInterpreterProgram(program, identity.Code{}) {
		t.Fatalf("%s is not classified as a shared interpreter", program)
	}
	account := "fixture-account"
	d, err := openTestApplications(t.TempDir(), account, func(context.Context, rights.Subject, string, string) (bool, error) { return true, nil })
	if err != nil {
		t.Fatal(err)
	}
	g := &applicationV3Gateway{directory: d, owned: map[string]*ownedApplicationSession{}}
	g.load = func(context.Context, *identity.Peer, string) (*applicationV3Kept, error) {
		t.Fatal("a shared interpreter's announcement reached the kept manifest")
		return nil, errApplicationV3NotFound
	}
	caller := applicationV3Caller{subject: rights.Subject{Account: account, Program: program}, peer: &identity.Peer{}, recheck: func() error { return nil }}
	change := g.announce(context.Background(), caller, "a3.1.fixture", legacy.ApplicationPresence{Application: "fixture", LeaseMs: 30000, Interfaces: []legacy.ApplicationInterface{}, Contexts: []legacy.ApplicationContext{}})
	if change.Outcome != legacy.ApplicationOutcomeForbidden || change.Reason != "script_host" || change.Instance != "" {
		t.Fatalf("announcement %+v", change)
	}
	if len(d.instances) != 0 {
		t.Fatalf("instances %v", d.instances)
	}
}
