package main

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// A registration file written while the messaging facts are read fails that
// read; the caller reads them again and gets its answer, as the runtime's
// shared preparation does.
func TestMessagingFactsReadAgainAfterAWriteDuringTheRead(t *testing.T) {
	f := newAnswererFixture(t)
	d := f.a.rights.applications
	var writes atomic.Int32
	d.partyFactsRead = func() {
		if writes.Add(1) != 1 {
			return
		}
		path := filepath.Join(d.dir, connectionsFile)
		raw, _ := os.ReadFile(path)
		if err := os.WriteFile(path, append(raw, ' '), 0o600); err != nil {
			t.Error(err)
		}
	}
	python := rwire.Subject{Account: f.answerer.Account, Program: filepath.Join(filepath.Dir(f.answerer.Program), "python.exe")}
	if err := os.WriteFile(python.Program, []byte("python"), 0o755); err != nil {
		t.Fatal(err)
	}
	if out := f.a.askForAnswering(testContext(t), answerer{subject: python}); out.Outcome != rwire.DecisionOutcomeForbidden {
		t.Fatalf("a script host's ask after a write during the read: %v (%d reads)", out.Outcome, writes.Load())
	}
	if writes.Load() < 2 {
		t.Fatalf("the facts were read %d times", writes.Load())
	}
}

// testContext is the context of a caller that waits as long as the test
// runs. A read for a caller without a deadline ends after decisionBudget, and
// a busy PC can take longer than that to read a file.
func testContext(t *testing.T) context.Context {
	ctx := t.Context()
	if deadline, ok := t.Deadline(); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline)
		t.Cleanup(cancel)
	}
	return ctx
}
