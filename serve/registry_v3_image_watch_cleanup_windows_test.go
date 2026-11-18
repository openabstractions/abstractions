//go:build windows

package main

import (
	"testing"

	identity "github.com/openabstractions/abstraction-identity"
)

// A saved provider launch retains its kept image's verdict with a watch on the
// image's folder. The registration fixture's directory, which has no
// applications host to close it, ends that watch when its test ends, and the
// watch's goroutine exits. A watch left running kept a synctest bubble waiting
// for its goroutines until the release test stage timed out.
func TestRegistrationFixtureEndsRetainedKeptImageWatch(t *testing.T) {
	var watched *applicationAgentWatch
	t.Run("launch", func(t *testing.T) {
		p, d, program := registry3LegacyFixture(t)
		registry3WriteLegacy(t, p.dir, registry3LegacyFile("kept-watch", program))
		if err := p.adoptProgramRegistrations(t.Context()); err != nil {
			t.Fatal(err)
		}
		registry3KeptLegacyFixtureImage(t, d, program)
		source, _, err := d.programImage(t.Context(), identity.NormalizeSubjectProgram(program))
		if err != nil || source == nil {
			t.Fatal("kept source", source, err)
		}
		held, err := d.recaptureKeptImage(t.Context(), *source)
		if err != nil {
			t.Fatal(err)
		}
		if err := held.Close(); err != nil {
			t.Fatal(err)
		}
		d.agentImages.mu.Lock()
		v, ok := d.agentImages.entries[keptImageVerdictKey+source.Program]
		d.agentImages.mu.Unlock()
		if !ok || v.watch == nil {
			t.Skip("the test binary's volume keeps no change journal or folder watch")
		}
		watched = v.watch
	})
	if watched == nil {
		return
	}
	if !watched.changed() {
		t.Fatal("the fixture directory left its kept image watch running after its test")
	}
	select {
	case <-watched.seen:
	case <-testWait(t):
		t.Fatal("the ended kept image watch's goroutine did not exit")
	}
}
