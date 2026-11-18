package main

import (
	"context"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	appservice "github.com/openabstractions/abstraction-facade/go/service/applications"
	"github.com/openabstractions/abstraction-identity/fileid"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDarwinVersionedHelperEnrollmentCollisionPreservesPriorProgram(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(root, "oa-opencode-integration-"+strings.Repeat("a", 64))
	foreign := filepath.Join(root, "oa-opencode-integration-"+strings.Repeat("a", 32)+strings.Repeat("b", 32))
	for _, path := range []string{program, foreign} {
		if err := os.WriteFile(path, []byte("inert image"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	id, err := fileid.Resolve(context.Background(), fileid.Self, program, fileid.Options{Links: fileid.RefuseLinks})
	if err != nil {
		t.Fatal(err)
	}
	image := &agentFixtureImage{program: program, key: id.Key()}
	name := agentImageApplication(image, "oa-opencode-integration")
	if len(name) > 64 || name != "oa-opencode-integration"+"-"+strings.Repeat("a", 32) {
		t.Fatal(name)
	}
	registered := false
	sets := 0
	entry := applications.AgentEnrollment{Application: name, Program: program, Revision: "fresh", State: applications.AgentEnrollmentStateNone}
	native := contextEnrollmentClient{read: func(_ context.Context, application string) (applications.AgentEnrollmentResult, error) {
		if application != name {
			t.Fatal(application)
		}
		if !registered {
			return applications.AgentEnrollmentResult{Outcome: applications.OutcomeUnknown}, nil
		}
		return applications.AgentEnrollmentResult{Outcome: applications.OutcomePage, Enrollment: &entry}, nil
	}, set: func(request applications.AgentEnrollmentRequest) (applications.AgentEnrollmentResult, error) {
		sets++
		if request.Application != name || request.ExpectedRevision != "fresh" {
			t.Fatal(request)
		}
		pending := entry
		pending.State = applications.AgentEnrollmentStatePending
		return applications.AgentEnrollmentResult{Outcome: applications.OutcomeApplied, Enrollment: &pending}, nil
	}}
	register := func(_ context.Context, d wire.ApplicationDescriptor) (wire.ApplicationChange, error) {
		if d.Name != name || d.Program != program {
			t.Fatal(d)
		}
		if err := appservice.ValidApplicationDescriptor(d); err != nil {
			t.Fatal(err)
		}
		registered = true
		return wire.ApplicationChange{Outcome: wire.ApplicationOutcomeApplied}, nil
	}
	if state, err := agentConnectionSetup(context.Background(), image, native, register, "oa-opencode-integration", "OpenCode integration", false, nil); err != nil || state != "pending" || sets != 1 {
		t.Fatal(state, err, sets)
	}
	entry.Program = foreign
	entry.State = applications.AgentEnrollmentStateEnrolled
	if _, err := agentConnectionSetup(context.Background(), image, native, register, "oa-opencode-integration", "OpenCode integration", false, nil); err == nil || sets != 1 {
		t.Fatal("colliding label admitted", err, sets)
	}
}
