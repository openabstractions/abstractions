package main

import (
	"os"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
)

// A member program or a source that holds no image is a state that does not
// pass by itself. Under a replaced source the placed member finishes and the
// member without an image leaves with its enrollment and pin; with the source
// installed the commit names the member as changed.
func TestUpdateWithoutAnImageNeverWaits(t *testing.T) {
	split := func(t *testing.T, spoil func(t *testing.T, run *selfRegisteredRun, request applications.AgentUpdateRequest)) {
		run, request := agentUpdateFixture(t)
		pins := keepPins(t, run, request)
		pending := answeredUpdate(t, run, request)
		placed := request
		placed.Members = request.Members[:1]
		publishAgentUpdateFixture(t, placed)
		other := request.Members[1]
		before, pin := run.d.unconfirmed[other.Application], pins.pin(updatedProgram(other))
		spoil(t, run, request)
		run.d.agentImages.forget()
		got := run.d.commitAgentUpdate(run.ctx, run.f.panel, pending.Intent)
		if got.Reason != "updated" || len(got.Enrollments) != 1 || got.Enrollments[0].Application != request.Members[0].Application {
			t.Fatalf("commit: %+v", got)
		}
		checkFinished(t, run, pins, request.Members[0])
		checkUnchanged(t, run, pins, other, before, pin)
	}
	t.Run("deleted_program", func(t *testing.T) {
		split(t, func(t *testing.T, run *selfRegisteredRun, request applications.AgentUpdateRequest) {
			for _, gone := range []string{updatedProgram(request.Members[1]), request.Members[1].StagedProgram} {
				if err := os.Remove(gone); err != nil {
					t.Fatal(err)
				}
			}
			replaceUpdateSource(t, run, request)
		})
	})
	t.Run("second_name", func(t *testing.T) {
		split(t, func(t *testing.T, run *selfRegisteredRun, request applications.AgentUpdateRequest) {
			program := updatedProgram(request.Members[1])
			if err := os.Link(program, program+".second"); err != nil {
				t.Fatal(err)
			}
			replaceUpdateSource(t, run, request)
		})
	})
	t.Run("empty_source", func(t *testing.T) {
		split(t, func(t *testing.T, run *selfRegisteredRun, request applications.AgentUpdateRequest) {
			if err := os.WriteFile(request.SourceProgram, nil, 0o600); err != nil {
				t.Fatal(err)
			}
		})
	})
	t.Run("folder_source", func(t *testing.T) {
		split(t, func(t *testing.T, run *selfRegisteredRun, request applications.AgentUpdateRequest) {
			if err := os.Remove(request.SourceProgram); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(request.SourceProgram, 0o700); err != nil {
				t.Fatal(err)
			}
		})
	})
	t.Run("source_installed", func(t *testing.T) {
		run, request := agentUpdateFixture(t)
		keepPins(t, run, request)
		pending := answeredUpdate(t, run, request)
		placed := request
		placed.Members = request.Members[:1]
		publishAgentUpdateFixture(t, placed)
		for _, gone := range []string{updatedProgram(request.Members[1]), request.Members[1].StagedProgram} {
			if err := os.Remove(gone); err != nil {
				t.Fatal(err)
			}
		}
		run.d.agentImages.forget()
		want := "image_changed:" + request.Members[1].Application
		if got := run.d.commitAgentUpdate(run.ctx, run.f.panel, pending.Intent); got.Reason != want {
			t.Fatalf("commit: %+v, want %s", got, want)
		}
	})
}
