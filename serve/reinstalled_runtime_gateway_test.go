package main

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-identity/fileid"
)

// An agent enrolled while no runtime was installed is refused as the
// shared gateway once a reinstalled runtime names its image. The image
// verdict an enrollment read keeps ends when the watch on the image's folder
// reports the reinstall's write, or at the latest after
// applicationAgentImageRecheck.
func TestReinstalledRuntimeExcludesItsGatewayAgain(t *testing.T) {
	for _, drop := range []struct {
		name string
		drop func(t *testing.T, run *selfRegisteredRun, program string)
	}{
		{name: "the folder watch reports the reinstall", drop: func(t *testing.T, run *selfRegisteredRun, program string) {
			// Without a change journal no verdict is kept and no watch is armed:
			// the next check reads the image again.
			stamp, err := readApplicationAgentStamp(program)
			if err != nil {
				t.Fatal(err)
			}
			if !stamp.witnessesEveryWrite() {
				return
			}
			before := admissionGeneration(run)
			// The reinstall writes beside the gateway's image.
			if err := os.WriteFile(filepath.Join(filepath.Dir(program), "openabstractions-reinstalled.txt"), []byte("reinstalled"), 0o644); err != nil {
				t.Fatal(err)
			}
			until := testWaitDeadline(t)
			for admissionGeneration(run) == before {
				if time.Now().After(until) {
					t.Fatal("the watch on the gateway's folder reported no change before the test's deadline")
				}
				time.Sleep(5 * time.Millisecond)
			}
		}},
		{name: "the kept verdict ages out", drop: func(t *testing.T, run *selfRegisteredRun, _ string) {
			later := time.Now().Add(applicationAgentImageRecheck)
			run.d.now = func() time.Time { return later }
		}},
	} {
		t.Run(drop.name, func(t *testing.T) {
			var mu sync.Mutex
			installedKey, installed := "", false
			saved := installedAgentGatewayKey
			t.Cleanup(func() { installedAgentGatewayKey = saved })
			installedAgentGatewayKey = func(context.Context) (string, bool, error) {
				mu.Lock()
				defer mu.Unlock()
				return installedKey, installed, nil
			}

			run := agent1478Fixture(t)
			run.d.agentExcluded = isolatedAgentGatewayExclusion
			gateway := run.f.answerer.Program
			agent1478Register(t, run, "agent", gateway)

			// No runtime installed: the gateway's file enrolls as an agent.
			agent1478Set(t, run, "agent", "", true)
			answer(t, run.f, agent1478Question(t, run, "agent").ID, "keep")
			agent1478Wait(t, run, "agent", "enrolled")
			if got := run.d.currentAgentEnrollment(run.ctx, "agent"); got.Enrollment == nil || got.Enrollment.State != applications.AgentEnrollmentStateEnrolled {
				t.Fatalf("enrollment before the reinstall: %+v", got)
			}

			// The reinstalled runtime names this same file as its gateway.
			held, err := fileid.Open(run.ctx, fileid.Self, gateway, fileid.Options{Links: fileid.RefuseLinks})
			if err != nil {
				t.Fatal(err)
			}
			key := held.FileID().Key()
			held.Close()
			mu.Lock()
			installedKey, installed = key, true
			mu.Unlock()
			drop.drop(t, run, gateway)

			if got := run.d.currentAgentEnrollment(run.ctx, "agent"); got.Enrollment == nil || got.Enrollment.State != applications.AgentEnrollmentStateNone {
				t.Fatalf("the stored enrollment after the reinstall: %+v", got)
			}
			got := run.d.setAgentEnrollment(run.ctx, run.f.panel, applications.AgentEnrollmentRequest{Application: "agent", Enabled: true})
			if got.Outcome != applications.OutcomeForbidden || got.Reason != "shared_gateway" {
				t.Fatalf("enrolling the reinstalled gateway: %+v", got)
			}
		})
	}
}

func admissionGeneration(run *selfRegisteredRun) uint64 {
	run.d.admissions.mu.Lock()
	defer run.d.admissions.mu.Unlock()
	return run.d.admissions.generation
}
