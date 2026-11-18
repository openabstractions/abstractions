//go:build oa_identitytest && windows

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	identity "github.com/openabstractions/abstraction-identity"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// The runtime's own rights start (composeRights) decides for a real unsigned
// app process it binds: the person's Allow holds for the
// image it was given to across a restart, and a new image written at the
// same path holds none of it and is asked again at first use.
func TestRuntimePinsAnUnsignedAppsGrantToItsImage(t *testing.T) {
	state := t.TempDir()
	var questions []rwire.Subject
	start := func() *runtimeRights {
		r := testRights(t, state)
		r.firstUse = func(_ context.Context, subject rwire.Subject, _ func() asks.Publisher, _, _ string) string {
			questions = append(questions, subject)
			return ""
		}
		return r
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	self, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	identity.IdentityTestTrust(t, map[string]identity.Code{})

	const action, resource = "abstraction.router/route", "pin-test-model"
	app := filepath.Join(t.TempDir(), "Tools", "Chat.exe")
	installPublisherApp(t, app, publisherAppBuild(t, self, "unsigned-1"))
	require := func(r *runtimeRights, peer *identity.Peer) string {
		err := r.Require(context.Background(), peer, action, resource)
		if err == nil {
			return "permitted"
		}
		var d interface{ DecisionOutcome() rwire.DecisionOutcome }
		if errors.As(err, &d) {
			return d.DecisionOutcome().String()
		}
		return "error: " + err.Error()
	}

	r := start()
	peer, stop := connectPublisherApp(t, app)
	if got := require(r, peer); got != "not_granted" || len(questions) != 1 {
		t.Fatalf("first use: %s, questions %d", got, len(questions))
	}
	if err := r.policy.Set(questions[0], action, resource, true); err != nil {
		t.Fatal(err)
	}
	if got := require(r, peer); got != "permitted" {
		t.Fatalf("after Allow: %s", got)
	}
	r.firstUse = nil
	stop()
	r.close()

	// A restart with the same image keeps the grant; nobody is asked.
	r = start()
	peer, stop = connectPublisherApp(t, app)
	if got := require(r, peer); got != "permitted" || len(questions) != 1 {
		t.Fatalf("after a restart: %s, questions %d", got, len(questions))
	}
	r.firstUse = nil
	stop()

	// A new image written at the same path keeps the permits stored and
	// switched off, and no separate first-use question replaces the review.
	second := publisherAppBuild(t, self, "unsigned-2")
	oldPin := r.policy.PinOf(context.Background(), rwire.Subject{Account: r.owner, Program: identity.CanonicalProgramPath(app)}).Digest
	askedChanged := 0
	r.policy.AskChangedProgram = func(_ context.Context, subject rwire.Subject, approved string, now rights.AppImage) bool {
		askedChanged++
		return approved == oldPin && now.Digest == buildSHA(second)
	}
	installPublisherApp(t, app, second)
	peer, stop = connectPublisherApp(t, app)
	if got := require(r, peer); got != "not_granted" || len(questions) != 1 || askedChanged != 1 {
		t.Fatalf("rewritten image: %s, first-use questions %d, changed questions %d", got, len(questions), askedChanged)
	}
	subject := rwire.Subject{Account: r.owner, Program: identity.CanonicalProgramPath(app)}
	if changed, err := r.policy.ResolveChangedProgram(context.Background(), subject, oldPin, buildSHA(second), true); err != nil || !changed {
		t.Fatalf("Allow for the new image = %v, %v", changed, err)
	}
	if got := require(r, peer); got != "permitted" {
		t.Fatalf("after the person's Allow for the new image: %s", got)
	}
	stop()
	r.close()
	if _, err := rights.VerifyAuditLog(rights.AuditPathFor(r.path)); err != nil {
		t.Fatalf("audit: %v", err)
	}
}
