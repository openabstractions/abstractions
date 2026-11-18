package main

import (
	"os"
	"path/filepath"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
)

// A Declare answered unavailable says which step could not run, and the
// runtime reports the error behind it.
func TestAnUnavailableDeclareNamesItsCause(t *testing.T) {
	closing := &runtimeProviders{closed: true}
	if change := closing.addLockedAdmitted(t.Context(), "", providerFile{}, nil, nil, nil, nil); change.Outcome != wire.DeclarationEditOutcomeUnavailable || change.Reason != "stopping" {
		t.Fatalf("closing runtime: %+v", change)
	}
	notAFolder := filepath.Join(t.TempDir(), "providers")
	if err := os.WriteFile(notAFolder, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var reported []error
	unread := &runtimeProviders{dir: notAFolder, disabledPath: filepath.Join(t.TempDir(), "disabled.json"), hostBindings: &runtimeHostBindings{},
		report: func(err error) { reported = append(reported, err) }}
	if change := unread.addLockedAdmitted(t.Context(), "", providerFile{}, nil, nil, nil, nil); change.Outcome != wire.DeclarationEditOutcomeUnavailable || change.Reason != "state" || len(reported) == 0 {
		t.Fatalf("unreadable state: %+v %v", change, reported)
	}
}
