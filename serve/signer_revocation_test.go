package main

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
)

var testSigner = identity.SignerKeys{Publisher: "authenticode-dn-sha256:" + strings.Repeat("a", 64), Issuer: "authenticode-issuer-dn-sha256:" + strings.Repeat("b", 64)}

// newTestRevocations is a background check whose fetch answers answer and
// whose finished checks the test reads from done.
func newTestRevocations(t *testing.T, answer func(program, fileKey string) revocationAnswer) (*signerRevocations, chan identity.SignerKeys, *int) {
	t.Helper()
	done := make(chan identity.SignerKeys, 8)
	fetches := 0
	var mu sync.Mutex
	clock := time.Unix(1_800_000_000, 0)
	r := &signerRevocations{life: t.Context(),
		fetch: func(_ context.Context, program, fileKey string) (revocationAnswer, error) {
			mu.Lock()
			fetches++
			mu.Unlock()
			return answer(program, fileKey), nil
		},
		now:  func() time.Time { return clock },
		done: func(k identity.SignerKeys) { done <- k },
	}
	return r, done, &fetches
}

func waitCheck(t *testing.T, done chan identity.SignerKeys) {
	t.Helper()
	select {
	case <-done:
	case <-t.Context().Done():
		t.Fatal("the background check did not finish")
	}
}

// A second unknown answer within the gap starts no fetch, and nothing runs
// while no answer is outstanding.
func TestRevocationFetchIsBoundedPerSigner(t *testing.T) {
	r, done, fetches := newTestRevocations(t, func(string, string) revocationAnswer { return revocationAnswer{keys: testSigner} })
	if !r.unknown(`C:\h.exe`, "k1", testSigner, nil) {
		t.Fatal("an unknown answer started no background check")
	}
	waitCheck(t, done)
	if r.unknown(`C:\h.exe`, "k1", testSigner, nil) {
		t.Fatal("a second unknown answer within the gap started a fetch")
	}
	if *fetches != 1 {
		t.Fatalf("%d fetches, want 1", *fetches)
	}
	if r.unknown(`C:\h.exe`, "k1", identity.SignerKeys{Publisher: testSigner.Publisher}, nil) {
		t.Fatal("a signer without an issuer key started a fetch")
	}
}

// An answer whose leaf keys are another signer's never revokes or clears.
func TestRevocationAnswerForOtherFileIgnored(t *testing.T) {
	other := identity.SignerKeys{Publisher: testSigner.Publisher, Issuer: "authenticode-issuer-dn-sha256:" + strings.Repeat("c", 64)}
	r, done, _ := newTestRevocations(t, func(string, string) revocationAnswer { return revocationAnswer{keys: other, state: revocationRevoked} })
	r.unknown(`C:\h.exe`, "k1", testSigner, nil)
	waitCheck(t, done)
	if got := r.state(testSigner); got != revocationUnknown {
		t.Fatalf("an answer for another signer set this one to %d", got)
	}
}

// A revoked answer empties the agent image caches, so every image of the
// signer is judged again at its next check, and runs the signer's revoked
// hooks once; a good answer changes nothing else.
func TestRevokedSignerDropsPublisherRules(t *testing.T) {
	for _, state := range []revocationState{revocationRevoked, revocationGood} {
		r, done, _ := newTestRevocations(t, func(string, string) revocationAnswer { return revocationAnswer{keys: testSigner, state: state} })
		var cache applicationAgentImages
		cache.entries = map[string]applicationAgentVerified{"p": {}}
		r.watch(&cache)
		hooks := 0
		r.unknown(`C:\h.exe`, "k1", testSigner, func() { hooks++ })
		waitCheck(t, done)
		if r.state(testSigner) != state {
			t.Fatalf("state %d, want %d", r.state(testSigner), state)
		}
		revoked := state == revocationRevoked
		if (len(cache.entries) == 0) != revoked || (hooks == 1) != revoked {
			t.Fatalf("answer %d: cache entries %d, hooks %d", state, len(cache.entries), hooks)
		}
	}
}

// Standing maintenance acts on a Release only after a known-good revocation
// answer for its signer.
func TestMaintenanceWaitsForGoodRevocation(t *testing.T) {
	old := agentUpdateImage{Key: "old-held-key", Hash: strings.Repeat("a", 64), Bytes: 32}
	pin := agentUpdateImage{Key: "next-held-key", Hash: strings.Repeat("b", 64), Bytes: 48}
	prior := agentNativeRelease{Component: agentReleaseComponent, PublisherKey: "authenticode-dn-sha256:" + strings.Repeat("c", 64), Channel: "stable", Release: [4]uint32{0, 9, 0, 1}, ImageKey: old.Key, ImageHash: old.Hash, ImageBytes: old.Bytes, Authenticated: true}
	capture := &agentMaintenanceCapture{Kept: agentKeptRelease{Current: prior}}
	next := cloneAgentRelease(&prior)
	next.Release[3]++
	next.ImageKey, next.ImageHash, next.ImageBytes = pin.Key, pin.Hash, pin.Bytes
	if eligible, _ := agentMaintenancePolicy(capture, old, applicationAgentImage{Release: next, Proof: identity.ProofBound}, pin); !eligible {
		t.Fatal("a newer release with a known revocation answer was not eligible")
	}
	if eligible, refuse := agentMaintenancePolicy(capture, old, applicationAgentImage{Release: next, Proof: identity.ProofBound, revocationUnknown: true}, pin); eligible || refuse {
		t.Fatalf("maintenance acted while revocation was unknown: eligible %v refuse %v", eligible, refuse)
	}
}

// A session already connected under a signer that the background check
// finds revoked loses that publisher's rules without reconnecting: the
// rights listener runs at once.
func TestBackgroundRevocationReachesLiveSession(t *testing.T) {
	r, done, _ := newTestRevocations(t, func(string, string) revocationAnswer {
		return revocationAnswer{keys: testSigner, state: revocationRevoked}
	})
	decided := 0
	r.onRevokedSigner(func() { decided++ })
	r.unknown(`C:\h.exe`, "k1", testSigner, nil)
	waitCheck(t, done)
	if decided != 1 {
		t.Fatalf("the live holders were decided again %d times, want 1", decided)
	}
}
