package main

import (
	"runtime"
	"testing"

	identity "github.com/openabstractions/abstraction-identity"
)

// A macOS image signed with a listed development certificate was recorded
// as trusted with no publisher name. Read again from the same file, it now
// names its development publisher, and the registration stays verified.
func TestNewlyReadDevPublisherOfTheSameFileIsUnchanged(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows named a development publisher before")
	}
	program := "/Users/someone/engines/llamacpp/llamacpp-provider"
	prior := &applicationV3Source{Program: program, FileKey: "dev:1/ino:2", Code: identity.Code{Trusted: true, Status: "valid"}, Proof: identity.ProofBound}
	name := identity.DevPublisherSubjectPrefix + "openabstractions-dev"
	now := identity.Code{Trusted: true, Status: "valid", Subject: name, Issuer: name, CommonName: name, Product: "org.openabstractions.engine", DevKeyID: "0123", DevPublisher: "openabstractions-dev"}
	verification, reason, _ := registrationImageVerdict(t.Context(), program, prior, prior.FileKey, now, identity.ProofBound, nil)
	if reason != "" {
		t.Fatalf("the same file reads %v %q", verification, reason)
	}
	other := *prior
	other.Code.Subject = "team ABCDE12345"
	if _, reason, _ := registrationImageVerdict(t.Context(), program, &other, prior.FileKey, now, identity.ProofBound, nil); reason != "identity:changed" {
		t.Fatalf("another recorded publisher reads %q", reason)
	}
}
