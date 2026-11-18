package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"

	cas "github.com/openabstractions/abstraction-cas/go"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// countMoves counts every pin move per program through pins.
func countMoves(run *selfRegisteredRun, pins *pinKeeper) map[string]int {
	var mu sync.Mutex
	moves := map[string]int{}
	run.d.moveProgramImage = func(ctx context.Context, s rights.Subject, old, staged string) (bool, error) {
		before := pins.pin(s.Program)
		moved, err := pins.move(ctx, s, old, staged)
		if pins.pin(s.Program) != before {
			mu.Lock()
			moves[s.Program]++
			mu.Unlock()
		}
		return moved, err
	}
	return moves
}

// stopBetweenRenames leaves m as a stop between the publisher's two renames
// does: the old image at the backup name, the staged copy kept, no program.
func stopBetweenRenames(t *testing.T, m applications.AgentUpdateMember) {
	t.Helper()
	if err := os.Rename(updatedProgram(m), m.StagedProgram+".previous"); err != nil {
		t.Fatal(err)
	}
}

func checkHolds(t *testing.T, program, want string) {
	t.Helper()
	got, err := os.ReadFile(program)
	if err != nil || !bytes.Equal(got, []byte(want)) {
		t.Fatalf("%s holds %q (%v), want %q", program, got, err, want)
	}
}

// A stop between the two renames of a helper replacement is finished by the
// next commit: the staged image takes the program name, every pin moves
// once and each member stays enrolled.
func TestStopBetweenRenamesFinishesTheReplacement(t *testing.T) {
	for _, replaced := range []bool{false, true} {
		name := "unchanged_source"
		if replaced {
			name = "replaced_source"
		}
		t.Run(name, func(t *testing.T) {
			run, request := agentUpdateFixture(t)
			pins := keepPins(t, run, request)
			moves := countMoves(run, pins)
			pending := answeredUpdate(t, run, request)
			placed := request
			placed.Members = request.Members[:1]
			publishAgentUpdateFixture(t, placed)
			stopBetweenRenames(t, request.Members[1])
			if replaced {
				replaceUpdateSource(t, run, request)
			}
			run.d.agentImages.forget()
			got := run.d.commitAgentUpdate(run.ctx, run.f.panel, pending.Intent)
			if got.Reason != "updated" || len(got.Enrollments) != 2 {
				t.Fatalf("commit: %+v", got)
			}
			for _, m := range request.Members {
				checkFinished(t, run, pins, m)
				checkHolds(t, updatedProgram(m), "new installed gateway")
				if n := moves[updatedProgram(m)]; n != 1 {
					t.Fatalf("%s pin moved %d times", m.Application, n)
				}
			}
		})
	}
}

// A commit while the publisher holds its lock during the gap waits; after
// the publisher's second rename it finishes with the published image.
func TestCommitDuringTheReplacementGapWaitsForThePublisher(t *testing.T) {
	run, request := agentUpdateFixture(t)
	pins := keepPins(t, run, request)
	moves := countMoves(run, pins)
	pending := answeredUpdate(t, run, request)
	placed := request
	placed.Members = request.Members[:1]
	publishAgentUpdateFixture(t, placed)
	other := request.Members[1]
	unlock, err := cas.LockContext(run.ctx, filepath.Join(filepath.Dir(updatedProgram(other)), ".oa-agent-update-batch"), false)
	if err != nil {
		t.Fatal(err)
	}
	stopBetweenRenames(t, other)
	run.d.agentImages.forget()
	if got := run.d.commitAgentUpdate(run.ctx, run.f.panel, pending.Intent); got.Reason != "update_pending" {
		unlock()
		t.Fatalf("commit during the gap: %+v", got)
	}
	if err := os.Rename(other.StagedProgram, updatedProgram(other)); err != nil {
		unlock()
		t.Fatal(err)
	}
	unlock()
	run.d.agentImages.forget()
	got := run.d.commitAgentUpdate(run.ctx, run.f.panel, pending.Intent)
	if got.Reason != "updated" || len(got.Enrollments) != 2 {
		t.Fatalf("commit: %+v", got)
	}
	for _, m := range request.Members {
		checkFinished(t, run, pins, m)
		if n := moves[updatedProgram(m)]; n != 1 {
			t.Fatalf("%s pin moved %d times", m.Application, n)
		}
	}
}

// A missing program whose answered update kept its staged copy and no
// backup gets the staged image; with the staged copy gone the proven
// previous image goes back to the program name and the member leaves with
// its pin unchanged.
func TestStopBetweenRenamesWithoutAStagedCopy(t *testing.T) {
	t.Run("staged_kept_is_placed", func(t *testing.T) {
		run, request := agentUpdateFixture(t)
		pins := keepPins(t, run, request)
		pending := answeredUpdate(t, run, request)
		placed := request
		placed.Members = request.Members[:1]
		publishAgentUpdateFixture(t, placed)
		other := request.Members[1]
		if err := os.Remove(updatedProgram(other)); err != nil {
			t.Fatal(err)
		}
		replaceUpdateSource(t, run, request)
		run.d.agentImages.forget()
		got := run.d.commitAgentUpdate(run.ctx, run.f.panel, pending.Intent)
		if got.Reason != "updated" || len(got.Enrollments) != 2 {
			t.Fatalf("commit: %+v", got)
		}
		checkHolds(t, updatedProgram(other), "new installed gateway")
		checkFinished(t, run, pins, other)
	})
	t.Run("staged_gone_puts_back", func(t *testing.T) {
		run, request := agentUpdateFixture(t)
		pins := keepPins(t, run, request)
		pending := answeredUpdate(t, run, request)
		placed := request
		placed.Members = request.Members[:1]
		publishAgentUpdateFixture(t, placed)
		other := request.Members[1]
		before, pin := run.d.unconfirmed[other.Application], pins.pin(updatedProgram(other))
		stopBetweenRenames(t, other)
		if err := os.Remove(other.StagedProgram); err != nil {
			t.Fatal(err)
		}
		replaceUpdateSource(t, run, request)
		got := run.d.commitAgentUpdate(run.ctx, run.f.panel, pending.Intent)
		if got.Reason != "updated" || len(got.Enrollments) != 1 {
			t.Fatalf("commit: %+v", got)
		}
		checkHolds(t, updatedProgram(other), "old "+other.Application)
		checkUnchanged(t, run, pins, other, before, pin)
		checkFinished(t, run, pins, request.Members[0])
	})
}

// A backup that cannot be read now keeps the update waiting; once it reads
// again, the previous image goes back and the member leaves unchanged.
func TestAnUnreadableBackupKeepsTheUpdateWaiting(t *testing.T) {
	run, request := agentUpdateFixture(t)
	pins := keepPins(t, run, request)
	pending := answeredUpdate(t, run, request)
	placed := request
	placed.Members = request.Members[:1]
	publishAgentUpdateFixture(t, placed)
	other := request.Members[1]
	before, pin := run.d.unconfirmed[other.Application], pins.pin(updatedProgram(other))
	stopBetweenRenames(t, other)
	if err := os.Remove(other.StagedProgram); err != nil {
		t.Fatal(err)
	}
	replaceUpdateSource(t, run, request)
	release := holdProgram(t, other.StagedProgram+".previous")
	run.d.agentImages.forget()
	got := run.d.commitAgentUpdate(run.ctx, run.f.panel, pending.Intent)
	release()
	if got.Reason != "update_pending" {
		t.Fatalf("commit while the backup is held: %+v", got)
	}
	run.d.agentImages.forget()
	got = run.d.commitAgentUpdate(run.ctx, run.f.panel, pending.Intent)
	if got.Reason != "updated" || len(got.Enrollments) != 1 {
		t.Fatalf("commit: %+v", got)
	}
	checkHolds(t, updatedProgram(other), "old "+other.Application)
	checkUnchanged(t, run, pins, other, before, pin)
}
