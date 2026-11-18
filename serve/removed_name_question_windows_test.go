//go:build windows

package main

import (
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
)

// A program the person removed registers again through the native path with
// the name check wired: it reads removed, and no name question opens.
func TestRemovedApplicationIsNotAskedItsName(t *testing.T) {
	run := newUnsignedRun(t, "ComfyUI")
	run.d.operator = func(program string) bool { return identity.SameSubjectProgram(program, run.f.panel.Program) }
	run.register(t)
	e, _, _ := run.entry()
	request := applications.ChangeRequest{Application: "comfyui", ExpectedRevision: e.Revision}
	if out := run.d.removeForPerson(run.ctx, run.f.panel, request, func() error { return nil }); out.Outcome != applications.OutcomeApplied {
		t.Fatalf("remove for person: %+v", out)
	}
	run.wireNamePending(t)
	out := run.d.registerApplicationV3(run.ctx, run.subject, fileid.Self, run.program, "")
	if out.Outcome != wire.ApplicationOutcomeForbidden || out.Reason != "removed" {
		t.Fatalf("a removed app registering again: %+v", out)
	}
	if q := receiveQuestions(run.selfRegisteredRun, run.subject.Program, "comfyui"); len(q) != 0 {
		t.Fatalf("a removed app was asked its name: %d questions", len(q))
	}
	if run.d.pending.count() != 0 {
		t.Fatal("a removed app's registration was held")
	}
}
