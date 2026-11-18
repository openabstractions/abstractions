package main

import (
	"os"
	"path/filepath"
	"testing"

	identity "github.com/openabstractions/abstraction-identity"
)

// On a PC without internet whose policy makes Windows check revocation on
// every verification, the signature's revocation cannot be answered, with or
// without revocation asked for. Each enrolled helper of our own publisher
// still matches its enrollment through its signer read with revocation
// faults ignored, so no saved permission is lost and nothing is asked. A
// chain that cannot be built keeps nothing. The stand-ins answer identical
// calls identically, as the policy makes Windows do.
func TestOfflinePCKeepsEveryEnrollmentOfOurSignedHelpers(t *testing.T) {
	const publisher = "OpenAbstractions"
	saved, savedIgnoring := verifyAgentPublisher, verifyAgentSignerIgnoringRevocation
	t.Cleanup(func() { verifyAgentPublisher, verifyAgentSignerIgnoringRevocation = saved, savedIgnoring })
	status := identity.StatusRevocationUnknown
	verifyAgentPublisher = func(f *os.File, opts *identity.Options) (identity.Code, identity.Proof, identity.SignerKeys, error) {
		return identity.Code{Status: status}, identity.ProofInvalid, identity.SignerKeys{}, nil
	}
	verifyAgentSignerIgnoringRevocation = func(f *os.File) (identity.Code, identity.Proof, identity.SignerKeys, error) {
		if status != identity.StatusRevocationUnknown {
			return identity.Code{Status: status}, identity.ProofInvalid, identity.SignerKeys{}, nil
		}
		return identity.Code{Trusted: true, Status: "valid", Subject: publisher}, identity.ProofBound, identity.SignerKeys{}, nil
	}
	for _, name := range []string{"oa-claude-integration", "oa-codex-integration", "oa-opencode-integration"} {
		program := filepath.Join(t.TempDir(), name+".exe")
		if err := os.WriteFile(program, []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
		status = identity.StatusRevocationUnknown
		image, err := readApplicationAgentImage(t.Context(), program, "")
		if err != nil {
			t.Fatal(err)
		}
		enrolled := selfMark{Trusted: true, Publisher: publisher, Agent: &applicationAgentMark{State: "enrolled"}}
		if !image.publisherNotRead || !agentImageBytesMatch(enrolled, image) {
			t.Fatalf("%s: offline, the enrollment of our signed helper no longer matches: %+v", name, image)
		}
		if other := (selfMark{Trusted: true, Publisher: "Another Publisher", Agent: &applicationAgentMark{}}); agentImageBytesMatch(other, image) {
			t.Fatalf("%s: offline, another publisher's enrollment matched", name)
		}
		status = "signed, but the certificate chain could not be built"
		image, err = readApplicationAgentImage(t.Context(), program, "")
		if err != nil {
			t.Fatal(err)
		}
		if !image.publisherNotRead || agentImageBytesMatch(enrolled, image) {
			t.Fatalf("%s: a chain that cannot be built kept the enrollment", name)
		}
	}
}
