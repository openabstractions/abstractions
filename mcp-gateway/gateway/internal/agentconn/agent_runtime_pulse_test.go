package agentconn

import (
	"context"
	"testing"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
)

// A pulse the same runtime publishes again, as on an enrollment change, moves
// the generation parked chats follow; a plain re-read of that runtime does not.
func TestSameRuntimePulseMovesTheGeneration(t *testing.T) {
	changes := &agentRuntimeChanges{changed: make(chan struct{}), done: make(chan struct{})}
	process := identity.Process{PID: 42, StartTime: time.Unix(1700000000, 0), Generation: 7}
	changes.observe(process, false)
	changes.observe(process, false)
	if got := changes.generation(); got != 1 {
		t.Fatalf("generation after two reads of one runtime = %d, want 1", got)
	}
	changes.observe(process, true)
	if got := changes.generation(); got != 2 {
		t.Fatalf("generation after a published pulse = %d, want 2", got)
	}
	next, err := changes.waitNext(t.Context(), 1)
	if err != nil || next != 2 {
		t.Fatalf("waitNext(1) = %d, %v; want 2", next, err)
	}
}

// One pulse wakes a parked chat once: after the wake it reads, a chat refused
// again waits for the next pulse and does not loop on the same one.
func TestOnePulseWakesAParkedChatOnce(t *testing.T) {
	changes := &agentRuntimeChanges{changed: make(chan struct{}), done: make(chan struct{})}
	process := identity.Process{PID: 42, StartTime: time.Unix(1700000000, 0), Generation: 7}
	changes.observe(process, false)
	parkedAt := changes.generation()
	changes.observe(process, true)
	now := func() time.Time { return time.Time{} }
	if wake := waitAgentRuntimeParked(t.Context(), changes, parkedAt, nil, nil, time.Time{}, now); wake != parkWakeReplaced {
		t.Fatalf("the pulse woke the parked chat with %d, want replaced", wake)
	}
	// The chat refused again parks at the generation it woke on. The same
	// pulse has no newer generation for it: only a cancelled wait ends it.
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	if next, err := changes.waitNext(ended, changes.generation()); err == nil {
		t.Fatalf("the same pulse woke the chat again at generation %d", next)
	}
}
