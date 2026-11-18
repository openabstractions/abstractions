package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
)

// On a PC without a network the cache holds no revocation answer. Our own
// helper connects at once by its signature, with no wait and no question,
// and one background check starts for its signer. A signer the background
// check found revoked is then judged as unsigned.
func TestOfflineRevocationKeepsHelperConnected(t *testing.T) {
	savedVerify, savedChecks := verifyAgentPublisher, signerRevocationChecks
	t.Cleanup(func() { verifyAgentPublisher, signerRevocationChecks = savedVerify, savedChecks })
	done := make(chan identity.SignerKeys, 4)
	fetches := 0
	savedFetch := fetchHeldRevocation
	t.Cleanup(func() { fetchHeldRevocation = savedFetch })
	// The online read answers as identity.FetchHeldFileRevocation does: the
	// leaf's keys with each state.
	state := identity.RevocationUnknown
	fetchHeldRevocation = func(*os.File) (identity.SignerKeys, identity.RevocationState, error) {
		fetches++
		return testSigner, state, nil
	}
	helper := filepath.Join(t.TempDir(), "helper.exe")
	if err := os.WriteFile(helper, []byte("helper"), 0o600); err != nil {
		t.Fatal(err)
	}
	held, err := fileid.Open(t.Context(), fileid.Self, helper, fileid.Options{Links: fileid.RefuseLinks})
	if err != nil {
		t.Fatal(err)
	}
	fileKey := held.FileID().Key()
	held.Close()
	signerRevocationChecks = &signerRevocations{life: t.Context(),
		fetch: fetchSignerRevocation,
		now:   func() time.Time { return time.Unix(1_800_000_000, 0) },
		done:  func(k identity.SignerKeys) { done <- k },
	}
	verifyAgentPublisher = func(_ *os.File, opts *identity.Options) (identity.Code, identity.Proof, identity.SignerKeys, error) {
		if opts != nil && opts.CheckRevocation {
			// An untrusted verdict carries no keys.
			return identity.Code{Status: identity.StatusRevocationUnknown}, identity.ProofInvalid, identity.SignerKeys{}, nil
		}
		return identity.Code{Trusted: true}, identity.ProofBound, testSigner, nil
	}
	code, proof, key, unknown, err := agentPublisherVerdict(nil, helper, fileKey, true, nil)
	if err != nil || !code.Trusted || proof != identity.ProofBound || key != testSigner.Publisher || !unknown {
		t.Fatalf("an offline revocation source made our helper untrusted: %+v %v %q %v %v", code, proof, key, unknown, err)
	}
	waitCheck(t, done)
	if fetches != 1 {
		t.Fatalf("%d background checks, want 1", fetches)
	}

	state = identity.RevocationRevoked
	signerRevocationChecks.now = func() time.Time { return time.Unix(1_800_000_000, 0).Add(signerRevocationGap) }
	agentPublisherVerdict(nil, helper, fileKey, true, nil)
	waitCheck(t, done)
	if signerRevocationChecks.state(testSigner) != revocationRevoked {
		t.Fatal("the revoked answer was not recorded for the signer")
	}
	if code, _, _, _, _ := agentPublisherVerdict(nil, helper, fileKey, true, nil); code.Trusted {
		t.Fatalf("a revoked signer was still trusted: %+v", code)
	}
}
