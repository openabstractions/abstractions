package main

import (
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
)

// A review answered before the publisher was recorded counts for the same
// program once the publisher is known: the digest binds the signer through
// the code, and the answer is not asked again.
func TestProgramReviewStoredWithoutPublisherStillCounts(t *testing.T) {
	stored := programReviewMember{record: registration.Registration{Source: registration.SourceSelfRegistration, State: registration.StatePendingApproval,
		IdentityEvidence: registration.IdentityEvidenceNone, Verification: registration.VerificationVerified}, fact: asks.ProgramReviewTarget{Program: "C:/apps/engine.exe", Image: "image", FileKey: "key", Spec: "spec"}}
	current := stored
	current.fact.Publisher = "Example Publisher"
	var code identity.Code
	var proof identity.Proof
	if digest := programReviewMemberDigest(stored, code, proof); digest == "" || digest != programReviewMemberDigest(current, code, proof) {
		t.Fatal("the stored review without a publisher no longer counts")
	}
	other := current
	other.fact.Image = "other image"
	if programReviewMemberDigest(other, code, proof) == programReviewMemberDigest(current, code, proof) {
		t.Fatal("another image counted as the reviewed one")
	}
}
