package main

import (
	"testing"

	identity "github.com/openabstractions/abstraction-identity"
)

// "Same maker" matches two Apple-anchored verdicts of one team whatever
// their signing identifiers; product continuity also needs the identifier.
// A held-file verdict on macOS names no issuer.
func TestTeamContinuityNeedsTheIdentifier(t *testing.T) {
	runtime := identity.Code{Trusted: true, TeamAnchored: true, TeamID: "ABCDE12345", Subject: "team ABCDE12345", Product: "org.openabstractions.runtime"}
	engine := runtime
	engine.Product = "org.openabstractions.engine"
	other := runtime
	other.TeamID, other.Subject = "ZYXWV54321", "team ZYXWV54321"
	if !samePriorPublisher(runtime, engine) || !samePriorPublisher(runtime, runtime) {
		t.Fatal("one team's verdicts are not the same maker")
	}
	if samePriorPublisher(runtime, other) {
		t.Fatal("another team is the same maker")
	}
	if !sameShippedPublisher(runtime, runtime) {
		t.Fatal("one team and identifier is not one product")
	}
	if sameShippedPublisher(runtime, engine) || sameShippedPublisher(runtime, other) {
		t.Fatal("another identifier or team is the same product")
	}
	unanchored := identity.Code{Trusted: true, TeamID: "ABCDE12345", Subject: "team ABCDE12345", Product: "org.openabstractions.runtime"}
	if samePriorPublisher(runtime, unanchored) || sameShippedPublisher(runtime, unanchored) {
		t.Fatal("an unanchored team matches an anchored one")
	}
}
