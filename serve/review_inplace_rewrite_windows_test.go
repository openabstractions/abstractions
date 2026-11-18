//go:build windows

package main

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// A same-account program rewrites an enrolled unsigned helper in place (same
// NTFS file ID, new bytes). Rights refuses the new image. The helper registers
// it. The amendment requires every read to answer "not connected".
func TestReviewInPlaceRewriteRejectedByRightsStaysConnected(t *testing.T) {
	var once sync.Once
	run, root := discoverAgentHelpers(t, func(run *unsignedRun, helper string) {
		once.Do(func() {
			agent1478Attach(t, run.selfRegisteredRun)
			r := run.f.a.rights
			if err := r.policy.RegisterAction(grants.ApplicationReceiveAction); err != nil {
				t.Fatal(err)
			}
			if err := r.policy.RegisterAction(ActionApplicationMessage); err != nil {
				t.Fatal(err)
			}
			run.d.receiveGrant = r.receiveGrant
			run.d.receiveReleased = r.releaseReceiveName
			run.d.roleDecode = func([]byte, string) (bool, error) { return false, nil }
			r.applications = run.d
			run.f.a.keepAgentEnrollments(run.ctx, run.d)
			if err := r.configureMessagePermits(run.d); err != nil {
				t.Fatal(err)
			}
		})
	})
	helper := updateOpenCodeHelper
	program := filepath.Join(root, helper, helper+".exe")
	subject := rwire.Subject{Account: run.d.owner, Program: identity.NormalizeSubjectProgram(program)}
	agent1478Set(t, run.selfRegisteredRun, helper, "", true)
	question := agent1478Question(t, run.selfRegisteredRun, helper)
	answer(t, run.f, question.ID, "keep")
	agent1478Wait(t, run.selfRegisteredRun, helper, "enrolled")
	if agentEnrollmentState(t, run, helper) != applications.AgentEnrollmentStateEnrolled {
		t.Fatal("not enrolled before the rewrite")
	}
	asked := 0
	run.d.imageContinues = func(context.Context, rwire.Subject, string, string, string) (bool, error) {
		asked++
		return false, nil
	}
	_, keyBefore := agentMarkFor(t, run, helper)
	raw, err := os.ReadFile(filepath.Join(integrationUpdateSources(t)[helper], "application-manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	// In place: the same file, truncated and written again.
	if err := os.WriteFile(program, manifestPE(raw, true), 0o600); err != nil {
		t.Fatal(err)
	}
	out := run.d.registerApplicationV3(run.ctx, subject, fileid.Self, program, "")
	if out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("the rewritten image did not register: %+v", out)
	}
	mark, keyAfter := agentMarkFor(t, run, helper)
	t.Logf("key before %q after %q mark key %q; Rights asked %d", keyBefore, keyAfter, mark.ProgramKey, asked)
	if state := agentEnrollmentState(t, run, helper); state != applications.AgentEnrollmentStateNone {
		t.Fatalf("an in-place rewrite Rights refused is still connected: %s (Rights asked %d times)", state, asked)
	}
}
