package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	legacy "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// A rights decision the runtime cannot make, here because its caller
// ended, answers Announce unavailable so the caller retries.
func TestApplicationV3AnnounceAnswersUnavailableWhenRightsAreUnavailable(t *testing.T) {
	program := filepath.Join(t.TempDir(), "helper.exe")
	if err := os.WriteFile(program, []byte("helper"), 0o700); err != nil {
		t.Fatal(err)
	}
	account := "fixture-account"
	d, err := openTestApplications(t.TempDir(), account, func(context.Context, rights.Subject, string, string) (bool, error) { return true, nil })
	if err != nil {
		t.Fatal(err)
	}
	subject := rights.Subject{Account: account, Program: program}
	// The caller's request ends while its rights decision is being made.
	ctx, cancel := context.WithCancel(context.Background())
	policy := &runtimeRights{}
	g := &applicationV3Gateway{directory: d, owned: map[string]*ownedApplicationSession{}, policy: policy}
	g.load = func(context.Context, *identity.Peer, string) (*applicationV3Kept, error) {
		cancel()
		return &applicationV3Kept{manifest: &registrationwire.Manifest{Name: "fixture"}, program: program, recheck: func(context.Context) error { return nil }, close: func() error { return nil }}, nil
	}
	caller := applicationV3Caller{subject: subject, peer: &identity.Peer{}, recheck: func() error { return nil }}
	change := g.announce(ctx, caller, "a3.1.fixture", legacy.ApplicationPresence{Application: "fixture", LeaseMs: 30000, Interfaces: []legacy.ApplicationInterface{}, Contexts: []legacy.ApplicationContext{}})
	if change.Outcome != legacy.ApplicationOutcomeUnavailable || change.Reason != "rights" || change.Instance != "" {
		t.Fatalf("announcement %+v, want unavailable for rights", change)
	}
}
