//go:build darwin && cgo

package main

import (
	"context"
	"strconv"
	"syscall"
	"testing"

	identity "github.com/openabstractions/abstraction-identity"
)

// A closed chat's helper starts on macOS from its held signed file, in the
// person's account and audit session, and the started process proves it runs
// the held code.
func TestDarwinMessageStartHoldsAndStartsSignedProgram(t *testing.T) {
	ctx := context.Background()
	self, err := identity.Self()
	if err != nil {
		t.Fatal(err)
	}
	account, err := self.Account()
	if err != nil {
		t.Fatal(err)
	}
	held, err := openMessageStartHeld(ctx, "/bin/sleep")
	if err != nil {
		t.Fatalf("hold signed program: %v", err)
	}
	binding := ownedApplicationBinding{application: "stand-in", runtimeEpoch: "epoch", manifestRevision: "revision", imageCode: "image", account: account, desktop: "darwin:" + strconv.FormatUint(uint64(self.AuditSessionID), 10)}
	allow := func(context.Context, ownedApplicationBinding) error { return nil }
	s, err := startOwnedApplication(ctx, held.OwnedImage(), binding, []string{"30"}, allow)
	if err != nil {
		t.Fatalf("start held program: %v", err)
	}
	b := s.bindingValue()
	defer func() { _ = syscall.Kill(b.pid, syscall.SIGKILL); _ = s.Close() }()
	if b.pid <= 0 || b.generation == 0 {
		t.Fatalf("started occurrence not bound: %+v", b)
	}
	if err := s.guard(ctx, b); err != nil {
		t.Fatalf("started process does not prove the held code: %v", err)
	}
}
