package main

import (
	"context"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-identity/fileid"
)

// A registration whose caller stopped waiting before its image was read
// answers unavailable, never refused, and registers nothing; the next try
// registers.
func TestARegistrationWhoseCallerStoppedIsUnavailable(t *testing.T) {
	run := newUnsignedRun(t, "ComfyUI")
	stopped, stop := context.WithCancel(run.ctx)
	stop()
	out := run.d.registerApplicationV3(stopped, run.subject, fileid.Self, run.program, "")
	if out.Outcome != wire.ApplicationOutcomeUnavailable {
		t.Fatalf("a stopped caller's registration answered %+v", out)
	}
	if _, _, ok := run.entry(); ok {
		t.Fatal("a stopped caller's registration registered the app")
	}
	run.register(t)
}
