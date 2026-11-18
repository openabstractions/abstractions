package main

import (
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"testing"
	"time"

	host "github.com/openabstractions/abstraction-facade/go/runtime"
)

// TestTheJobDrainFitsTheSupervisorsShutdownWait holds RUN-U3 against RUN-S4:
// the runtime drains its jobs inside the time the supervisor waits before it
// forces the child, with a second left for the other services to close, and
// both fit inside the service manager's stop wait.
func TestTheJobDrainFitsTheSupervisorsShutdownWait(t *testing.T) {
	if host.JobDrainBound+time.Second > oasetup.RuntimeShutdownWait {
		t.Fatalf("the job drain (%s) leaves under a second of the supervisor's %s shutdown wait", host.JobDrainBound, oasetup.RuntimeShutdownWait)
	}
	if oasetup.RuntimeShutdownWait+oasetup.RuntimeForceWait > oasetup.HostStopWait {
		t.Fatalf("the child's shutdown (%s) and force (%s) waits exceed the service stop wait %s", oasetup.RuntimeShutdownWait, oasetup.RuntimeForceWait, oasetup.HostStopWait)
	}
}
