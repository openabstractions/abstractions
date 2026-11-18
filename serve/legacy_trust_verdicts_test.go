package main

import (
	"testing"
	"time"
)

// A kept stored-descriptor verdict is read again after a signer is found
// revoked and after the catalogs folder changes.
func TestKeptLegacyVerdictDropsOnRevocationAndCatalogChange(t *testing.T) {
	var v legacyTrustVerdicts
	stamp := applicationAgentStamp{Key: "k", Journal: 1}
	now := time.Unix(1_800_000_000, 0)
	catalogs := &applicationAgentWatch{stop: func() {}, seen: make(chan struct{})}
	v.keep("p", stamp, now, nil, catalogs)
	if _, ok := v.current("p", stamp, now, catalogs); !ok {
		t.Fatal("the verdict was not kept")
	}

	r, done, _ := newTestRevocations(t, func(string, string) revocationAnswer {
		return revocationAnswer{keys: testSigner, state: revocationRevoked}
	})
	r.onRevokedSigner(v.forget)
	r.unknown(`C:\h.exe`, "k1", testSigner, nil)
	waitCheck(t, done)
	if _, ok := v.current("p", stamp, now, catalogs); ok {
		t.Fatal("a revoked signer left the kept verdict in place")
	}

	v.keep("p", stamp, now, nil, catalogs)
	catalogs.close()
	if _, ok := v.current("p", stamp, now, catalogs); ok {
		t.Fatal("a catalogs change left the kept verdict in place")
	}
}
