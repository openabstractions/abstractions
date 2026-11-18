//go:build oa_identitytest && windows

package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	identity "github.com/openabstractions/abstraction-identity"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// A signed agent app in the person's folder, connected with its maker
// recorded, keeps its enrollment across the same maker's next release with no
// question. The builds are real files; their maker comes from the
// oa_identitytest trust hook, as in the other signed-update tests, because
// the tests have no signing key. The pin moves first; the runtime ends before
// the directory records and starts again, and the enrollment still stands
// with nothing asked. The old release's process, moved aside while it runs,
// keeps its permission. Another maker's build is not carried.
func TestSignedAgentUpdateCarriesAcrossARuntimeEndBetweenItsWrites(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	maker := identity.Code{Trusted: true, Status: "valid", Organization: "Example Software Ltd", CommonName: "Example Software Ltd", Country: "GB",
		Subject: "Example Software Ltd", Product: "Example Agent", OriginalName: "Chat.exe"}
	stranger := maker
	stranger.Organization, stranger.CommonName, stranger.Subject = "Other Publisher Inc", "Other Publisher Inc", "Other Publisher Inc"
	first, second, other := publisherAppBuild(t, raw, "carry-n"), publisherAppBuild(t, raw, "carry-n1"), publisherAppBuild(t, raw, "carry-other")
	identity.IdentityTestTrust(t, map[string]identity.Code{buildSHA(first): maker, buildSHA(second): maker, buildSHA(other): stranger})

	app := filepath.Join(t.TempDir(), "Chat", "Chat.exe")
	installPublisherApp(t, app, first)
	run := agent1478Fixture(t)
	const name = "native-agent"
	program := identity.NormalizeSubjectProgram(app)
	agent1478Register(t, run, name, program)
	agent1478Set(t, run, name, "", true)
	answer(t, run.f, agent1478Question(t, run, name).ID, "keep")
	agent1478Wait(t, run, name, "enrolled")

	state := t.TempDir()
	r := testRights(t, state)
	subject := rwire.Subject{Account: r.owner, Program: program}
	const action, resource = "abstraction.router/route", "signed-carry"
	// The Connect's rights write, as the Panel's Connect makes it for a
	// signed image: the held digest with the verdict of the same bytes.
	connect := rights.ConnectProgram{Path: program, SHA256: buildSHA(first), Size: int64(len(first)), Code: maker, Proof: identity.ProofBound}
	if _, err := r.policy.WriteConnectRules(run.ctx, name, strings.Repeat("f", 48), []rwire.PolicyRule{{Subject: subject, Action: action, Resource: resource, Permit: true}},
		[]rights.ConnectProgram{connect}, run.f.panel, false, func() error { return nil }, nil); err != nil {
		t.Fatal(err)
	}
	run.d.connectRules = r
	old, stopOld := connectPublisherApp(t, app)
	defer stopOld()
	if err := r.Require(run.ctx, old, action, resource); err != nil {
		t.Fatalf("release N: %v", err)
	}

	// The update moves the running file aside and places N+1 at its path.
	if err := os.Rename(app, app+".old"); err != nil {
		t.Fatal(err)
	}
	installPublisherApp(t, app, second)
	f, err := os.Open(app)
	if err != nil {
		t.Fatal(err)
	}
	key, err := identity.FileKeyOf(f)
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := r.policy.FollowProgramImage(run.ctx, subject, name, key, buildSHA(second)); err != nil || !ok {
		t.Fatalf("the same maker's release was not accepted: %v %v", ok, err)
	}
	// The runtime ends between the pin and the directory records.
	r.close()
	run.restart(t)
	r = testRights(t, state)
	defer r.close()
	run.d.connectRules = r
	run.d.operator = run.f.a.rights.isOperator
	run.d.agentExcluded = func(context.Context, string, string) (bool, error) { return false, nil }
	if got := run.d.currentAgentEnrollment(run.ctx, name); got.Enrollment == nil || got.Enrollment.State != applications.AgentEnrollmentStateEnrolled {
		t.Fatalf("release N+1 after the restart: %+v", got)
	}
	next, stopNext := connectPublisherApp(t, app)
	defer stopNext()
	if err := r.Require(run.ctx, next, action, resource); err != nil {
		t.Fatalf("release N+1: %v", err)
	}
	if err := r.Require(run.ctx, old, action, resource); err != nil {
		t.Fatalf("the open chat's release N process was refused: %v", err)
	}
	if pending := run.f.a.book.List(true); len(pending) != 0 {
		t.Fatalf("the update asked: %+v", pending)
	}

	// Another maker's build at the path is not carried.
	if err := os.Rename(app, app+".n1"); err != nil {
		t.Fatal(err)
	}
	installPublisherApp(t, app, other)
	f, err = os.Open(app)
	if err != nil {
		t.Fatal(err)
	}
	key, _ = identity.FileKeyOf(f)
	f.Close()
	if ok, err := r.policy.FollowProgramImage(run.ctx, subject, name, key, buildSHA(other)); err != nil || ok {
		t.Fatalf("another maker's build was accepted: %v %v", ok, err)
	}
	if got := run.d.currentAgentEnrollment(run.ctx, name); got.Enrollment != nil && got.Enrollment.State == applications.AgentEnrollmentStateEnrolled {
		t.Fatal("another maker's build kept the enrollment")
	}
}
