package main

import (
	"bytes"
	"errors"
	"fmt"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	"log"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	identity "github.com/openabstractions/abstraction-identity"

	logwire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
)

// While a runtime's store is open, its own diagnostics are records of the
// runtime's program (designs/0.9.0/logging.md 3.1, L3): a capability's
// error through the runtime's reporter at WARN, a package's log.Printf at
// INFO, an slog line at its level and a complaint at WARN. `openabstractions
// logs`, which reads view@1 as the Panel's Logs page does, shows them. Once
// the store has closed, a diagnostic is a host log line again.
func TestRuntimeDiagnosticsAreRecordsOfTheRuntime(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	savedOutput, savedFlags, savedSlog := log.Writer(), log.Flags(), slog.Default()
	t.Cleanup(func() {
		log.SetOutput(savedOutput)
		log.SetFlags(savedFlags)
		slog.SetDefault(savedSlog)
	})
	options, _ := isolatedRuntime(t)
	stop := startInferenceRuntime(t, options)
	id := fmt.Sprintf("diag%d", time.Now().UnixNano())
	runtimeReporter(os.Stderr)(fmt.Errorf("inference: fixture refusal %s", id))
	log.Printf("download archive: fixture line %s", id)
	slog.Error("fixture slog line "+id, "component", "fixture")
	complain("runtime: fixture complaint", id)

	want := map[string]int64{
		"inference: fixture refusal " + id:     int64(logstore.LevelWarn),
		"download archive: fixture line " + id: int64(logstore.LevelInfo),
		"fixture slog line " + id:              int64(logstore.LevelError),
		"fixture complaint " + id:              int64(logstore.LevelWarn),
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var out, diagnostics bytes.Buffer
	found := map[string]logwire.ViewRow{}
	for deadline := time.Now().Add(30 * time.Second); len(found) < len(want) && time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		out.Reset()
		diagnostics.Reset()
		if err := logsCommand(withRuntimeProgram(t, []string{"--endpoint", options.endpoint, "--timeout", "30s", "--json", "--source", "oa", "--text", id}), &out, &diagnostics); err != nil {
			t.Fatalf("logs: %v\n%s", err, diagnostics.String())
		}
		for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
			if line == "" {
				continue
			}
			row, err := logwire.DecodeViewRow([]byte(line))
			if err != nil {
				t.Fatalf("row %q: %v", line, err)
			}
			if _, ok := want[row.Record.Msg]; ok {
				found[row.Record.Msg] = *row
			}
		}
	}
	for message, level := range want {
		row, ok := found[message]
		if !ok {
			t.Fatalf("no record %q in:\n%s\n%s", message, out.String(), diagnostics.String())
		}
		if row.Record.Level != level || !identity.SameSubjectProgram(row.Program, identity.CanonicalProgramPath(self)) {
			t.Errorf("record %q: level %d program %q, want level %d from %s", message, row.Record.Level, row.Program, level, self)
		}
	}
	if found["fixture slog line "+id].Record.Attrs["component"] != "fixture" {
		t.Errorf("the slog line lost its attribute: %+v", found["fixture slog line "+id].Record)
	}

	stop()
	if runtimeDiag.Load() != nil {
		t.Fatal("diagnostics still go to a closed store")
	}
	var host bytes.Buffer
	runtimeReporter(&host)(errors.New("after the store closed"))
	if !strings.HasSuffix(host.String(), "] runtime: after the store closed\n") {
		t.Fatalf("a diagnostic after the store closed is %q", host.String())
	}
}
