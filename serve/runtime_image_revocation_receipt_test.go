package main

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	cas "github.com/openabstractions/abstraction-cas/go"
	inference "github.com/openabstractions/abstraction-inference/go"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// An image revocation drops the receipts of the automatic rules it removed,
// so the next sweep writes them again. A rule the person removed keeps its
// receipt and stays removed. The rights package proves a re-pin's removal
// carries the image cause (TestNewUnsignedImageDropsPermitsAndKeepsBlocks).
func TestImageRevocationClearsOnlyItsReceipts(t *testing.T) {
	ctx := t.Context()
	r := testRights(t, t.TempDir())
	t.Cleanup(r.close)
	if err := r.install([]string{inference.ActionComplete}, nil); err != nil {
		t.Fatal(err)
	}
	r.policy.CurrentHostBinding = func(string) (string, bool) { return "fixture-binding", true }
	if err := r.policy.AdoptHostBindings(ctx, map[string]string{}); err != nil {
		t.Fatal(err)
	}
	subject := r.self()
	lend := rwire.PolicyRule{Subject: subject, Action: inference.ActionComplete, Resource: inference.ResourceHost("revoked"), Permit: true}
	hold := rwire.PolicyRule{Subject: subject, Action: inference.ActionComplete, Resource: inference.ResourceHost("removed"), Permit: true}
	rules := []rwire.PolicyRule{lend, hold}
	edit := rights.RuleEdit{By: subject, Why: providerAddWhy}
	if err := r.ensureAutomaticPermissions(ctx, rules, edit); err != nil {
		t.Fatal(err)
	}
	c := &rightsChanges{r: r, now: time.Now}
	for _, rule := range rules {
		result := c.applyNow(ctx, subject, rwire.PolicyChange{Kind: rwire.ChangeKindRevokeRule, Rule: &rule}, routeAllowed)
		if result.State.Outcome != rwire.ChangeRequestOutcomeApplied {
			t.Fatalf("remove %s: %+v", rule.Resource, result)
		}
	}
	// The person removed one; an image revocation removed the other, and the
	// runtime's removal hook drops what that revocation removed.
	if err := r.forgetAutomaticReceipts(ctx, []appliedRule{automaticPermissionTarget(lend)}); err != nil {
		t.Fatal(err)
	}
	if err := r.ensureAutomaticPermissions(ctx, rules, edit); err != nil {
		t.Fatal(err)
	}
	if got := r.policy.ReadRule(subject, lend.Action, lend.Resource); got.Outcome != rwire.RuleReadOutcomeFound {
		t.Fatalf("the revoked automatic rule was not written again: %+v", got)
	}
	if got := r.policy.ReadRule(subject, hold.Action, hold.Resource); got.Outcome == rwire.RuleReadOutcomeFound {
		t.Fatalf("the person's removal came back: %+v", got)
	}
}

// A revocation whose receipts cannot be cleared within the read budget writes
// a log line: the rules it removed stay off until the receipts go.
func TestImageRevocationReceiptFailureIsLogged(t *testing.T) {
	ctx := t.Context()
	r := testRights(t, t.TempDir())
	t.Cleanup(r.close)
	if err := r.install([]string{inference.ActionComplete}, nil); err != nil {
		t.Fatal(err)
	}
	held, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		done <- cas.ChangeLimitContext(context.Background(), r.marker, maxDefaultsMarker, func(cur []byte) ([]byte, error) {
			close(held)
			<-release
			return cur, nil
		})
	}()
	<-held
	before := slog.Default()
	var out bytes.Buffer
	slog.SetDefault(slog.New(slog.NewTextHandler(&out, nil)))
	target := appliedRule{r.self().Program, inference.ActionComplete, inference.ResourceHost("revoked")}
	err := r.forgetAutomaticReceipts(ctx, []appliedRule{target})
	slog.SetDefault(before)
	close(release)
	if waitErr := <-done; waitErr != nil {
		t.Fatal(waitErr)
	}
	if err == nil || !strings.Contains(out.String(), "receipts could not be cleared") {
		t.Fatalf("error %v, log %q", err, out.String())
	}
}
