package main

import (
	"context"
	"testing"
)

// TestAPackagePassThatCannotRunHoldsNoCall asks for an installation pass
// where none can run. With no pass worker the request counts nothing, and
// a pass that ends before it can read the folders still answers the
// requests made before it began: a later call does not wait.
func TestAPackagePassThatCannotRunHoldsNoCall(t *testing.T) {
	p := &runtimeProviders{}
	p.requestPackagePass()
	if p.packagePassDue != 0 {
		t.Fatalf("a request without a pass worker counted %d", p.packagePassDue)
	}
	p.packagePassDue = 1
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	if p.discoverInstallation(ended) {
		t.Fatal("a pass with an ended context ran")
	}
	if waited, err := p.awaitProjection(t.Context()); waited || err != nil {
		t.Fatalf("a call after a pass that could not run waited=%t err=%v", waited, err)
	}
}
