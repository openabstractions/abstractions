package main

import (
	"os"
	"path/filepath"
	"testing"
)

// A signer the background check found revoked stays revoked after a
// restart with no network: the restarted runtime reads it from its own
// state and fetches nothing.
func TestRevokedSignerStaysRevokedAfterRestart(t *testing.T) {
	store := filepath.Join(t.TempDir(), "revoked-signers")
	before, done, _ := newTestRevocations(t, func(string, string) revocationAnswer {
		return revocationAnswer{keys: testSigner, state: revocationRevoked}
	})
	before.keepIn(store)
	before.unknown(`C:\h.exe`, "k1", testSigner, nil)
	waitCheck(t, done)

	after, _, fetches := newTestRevocations(t, func(string, string) revocationAnswer { return revocationAnswer{} })
	after.keepIn(store)
	if after.state(testSigner) != revocationRevoked {
		t.Fatalf("after a restart the signer reads %d, want revoked", after.state(testSigner))
	}
	if after.unknown(`C:\h.exe`, "k1", testSigner, nil) || *fetches != 0 {
		t.Fatalf("a kept revoked signer was fetched again: %d", *fetches)
	}
}

// A deleted or damaged state reads as unknown, never good: the next
// verification starts one background check.
func TestDeletedRevocationStateReadsUnknown(t *testing.T) {
	for _, damage := range []func(string) error{os.Remove, func(p string) error { return os.WriteFile(p, []byte("one key only\n"), 0o600) }} {
		store := filepath.Join(t.TempDir(), "revoked-signers")
		before, done, _ := newTestRevocations(t, func(string, string) revocationAnswer {
			return revocationAnswer{keys: testSigner, state: revocationRevoked}
		})
		before.keepIn(store)
		before.unknown(`C:\h.exe`, "k1", testSigner, nil)
		waitCheck(t, done)
		if err := damage(store); err != nil {
			t.Fatal(err)
		}

		after, done, fetches := newTestRevocations(t, func(string, string) revocationAnswer { return revocationAnswer{keys: testSigner} })
		after.keepIn(store)
		if after.state(testSigner) != revocationUnknown {
			t.Fatalf("a lost state reads %d, want unknown", after.state(testSigner))
		}
		if !after.unknown(`C:\h.exe`, "k1", testSigner, nil) {
			t.Fatal("the next verification started no background check")
		}
		waitCheck(t, done)
		if *fetches != 1 {
			t.Fatalf("%d fetches, want 1", *fetches)
		}
	}
}
