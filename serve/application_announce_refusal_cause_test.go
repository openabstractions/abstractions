package main

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	identity "github.com/openabstractions/abstraction-identity"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

func TestAnnounceFromAnotherProgramLogsItsCause(t *testing.T) {
	ctx := t.Context()
	d := registration1459Directory(t, t.TempDir())
	program := registration1459Program("held.exe")
	registration1459Publish(t, d, "fixture", program, "Fixture", "operator", "")
	var out bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&out, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	moved := rights.Subject{Account: d.owner, Program: program + ".aside"}
	process := identity.Process{PID: 7, StartTime: time.Now().Add(-time.Minute), Generation: 1}
	got := d.announceFromProcess(ctx, moved, "desktop", &process, wire.ApplicationPresence{Application: "fixture", LeaseMs: 30000})
	if got.Outcome != wire.ApplicationOutcomeForbidden {
		t.Fatalf("outcome %v, want forbidden", got.Outcome)
	}
	if line := out.String(); !strings.Contains(line, "presence: announce refused") || !strings.Contains(line, "another program than the registered one") {
		t.Fatalf("refusal log %q names no cause", line)
	}
}
