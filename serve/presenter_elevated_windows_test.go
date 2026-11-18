//go:build windows

package main

import (
	"context"
	"os"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	identity "github.com/openabstractions/abstraction-identity"
	inference "github.com/openabstractions/abstraction-inference/go"
	resourceservice "github.com/openabstractions/abstraction-resource/go/service"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// RULING-2026-12-06-presenter-declarer item 3 for an elevated Presenter:
// with the elevated-callers default on, the Presenter's bound process is an
// exempt caller, and its standing declaration still writes its rules as
// automatic grants alone. A lend rule the person revoked after residency was
// withdrawn stays absent when the Presenter declares residency afresh. The
// Presenter is a copy of this test's image, started and bound by the kernel.
func TestElevatedPresenterKeepsARemovedRuleRemoved(t *testing.T) {
	self := testProgram(t)
	// A copy: a second name for the running test image could not be
	// removed at cleanup.
	f := newPresenterFixtureFrom(t, func(path string) error {
		image, err := os.ReadFile(self)
		if err != nil {
			return err
		}
		return os.WriteFile(path, image, 0o755)
	})
	residency := presenterResidency(f)
	if change := f.edit(t, residency); change.Outcome != wire.DeclarationEditOutcomeApplied {
		t.Fatalf("the Presenter's residency: %+v", change)
	}
	by := rwire.Subject{Account: f.r.owner, Program: f.presenter}
	caller := inference.Subject{Account: f.r.owner, Program: f.presenter}
	_, revision, err := f.p.read()
	if err != nil {
		t.Fatal(err)
	}
	if change := f.registry.Withdraw(context.Background(), caller, revision, residency.Name); change.Outcome != wire.DeclarationEditOutcomeApplied {
		t.Fatalf("withdraw: %+v", change)
	}
	subject := rwire.Subject{Account: f.r.owner, Program: residency.Program}
	if err := f.r.policy.Revoke(subject, resourceservice.LendAction, "card:0"); err != nil {
		t.Fatal(err)
	}

	defaults, _, err := f.r.policy.DefaultsSnapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if edit, err := f.r.policy.SetDefault(defaults, rights.DefaultElevatedCallers, true, f.r.self(), func() error { return nil }); err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatal(edit, err)
	}
	// The registry line an earlier release wrote, which the Presenter replaces.
	f.earlierResidencyLine(t)
	f.r.peerElevated = func(*identity.Peer) bool { return true }
	ctx := inference.WithPeer(context.Background(), runtimeImagePeer(t, f.presenter))
	if !f.changes.exempt(ctx, boundPeer(ctx, by), by) {
		t.Fatal("the bound Presenter is not an exempt elevated caller")
	}
	_, revision, err = f.p.read()
	if err != nil {
		t.Fatal(err)
	}
	if change := f.registry.ReplacePinned(ctx, caller, revision, wire.PinnedDeclaration{Declaration: residency}); change.Outcome != wire.DeclarationEditOutcomeApplied {
		t.Fatalf("the elevated Presenter's residency: %+v", change)
	}
	if read := f.r.policy.ReadRule(subject, resourceservice.LendAction, "card:0"); read.Outcome != rwire.RuleReadOutcomeUnknown {
		t.Fatalf("the removed lend rule came back: %+v", read)
	}
}
