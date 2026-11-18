package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/client"

	logwire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
)

// `openabstractions logs` reads the unified view, view@1, served by the
// runtime host with the shipped rights gating: this program's own records
// newest first, the native sources it holds no permission for named once on
// standard error, --json as one ViewRow per line, --level and --text applied
// by the service, and --follow printing a record written while it waits.
func TestLogsReadsTheUnifiedView(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	options, raw, _ := memoryRuntime(t, ctx, nil)
	log, err := fixtureMachine(t, options.Endpoint).ResolveLoggingSink(ctx, client.Requirements{})
	if err != nil {
		t.Fatal(err)
	}
	id := fmt.Sprintf("%d", time.Now().UnixNano())
	if err := log.WithContext(ctx).Write(logRecord(int64(logstore.LevelInfo), "view info "+id, nil)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	if err := log.WithContext(ctx).Write(logRecord(int64(logstore.LevelWarn), "view warning "+id, nil)); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(10 * time.Second); len(raw.ReadMemory(logstore.MemoryQuery{Limit: 256}).Records) < 2; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("records never reached the ring")
		}
	}
	run := func(args ...string) (string, string, error) {
		t.Helper()
		var out, diagnostics bytes.Buffer
		err := logsCommand(append(append([]string{"--endpoint", options.Endpoint}, runtimeProgramArgs(t)...), args...), &out, &diagnostics)
		return out.String(), diagnostics.String(), err
	}

	out, diagnostics, err := run("--timeout", "30s")
	if err != nil {
		t.Fatalf("logs: %v\n%s\n%s", err, out, diagnostics)
	}
	info, warning := strings.Index(out, "view info "+id), strings.Index(out, "view warning "+id)
	if info < 0 || warning < 0 || warning > info {
		t.Fatalf("not newest first:\n%s", out)
	}
	if !strings.Contains(out, " WARN  ") {
		t.Fatalf("no level word:\n%s", out)
	}
	// The command holds no source read; the service names each source.
	for _, source := range platformLogSources() {
		if !strings.Contains(diagnostics, source) {
			t.Errorf("refused source %s not named: %q", source, diagnostics)
		}
	}

	out, _, err = run("--timeout", "30s", "--json", "--source", "oa", "--level", "warn")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	seen := false
	for _, line := range lines {
		row, err := logwire.DecodeViewRow([]byte(line))
		if err != nil {
			t.Fatalf("line %q: %v", line, err)
		}
		if row.Source != "oa" || row.Record.Level < int64(logstore.LevelWarn) {
			t.Fatalf("row %+v", row)
		}
		seen = seen || row.Record.Msg == "view warning "+id
	}
	if !seen {
		t.Fatalf("--json lacks the warning:\n%s", out)
	}

	out, _, err = run("--timeout", "30s", "--source", "oa", "--text", "VIEW INFO "+id)
	if err != nil || !strings.Contains(out, "view info "+id) || strings.Contains(out, "view warning "+id) {
		t.Fatalf("--text: %v\n%s", err, out)
	}

	// Following prints a record written while it waits, then ends with the
	// command's own deadline.
	var followed lockedBuffer
	done := make(chan error, 1)
	go func() {
		done <- logsCommand(append(append([]string{"--endpoint", options.Endpoint}, runtimeProgramArgs(t)...), "--follow", "--source", "oa", "--timeout", "4s"), &followed, io.Discard)
	}()
	// Write until the follow shows the record or ends. It shows only records
	// written after it began, and a loaded machine begins it late.
	ended := false
	for !ended && !strings.Contains(followed.String(), "view followed "+id) {
		if err := log.WithContext(ctx).Write(logRecord(int64(logstore.LevelInfo), "view followed "+id, nil)); err != nil {
			t.Fatal(err)
		}
		select {
		case <-done:
			ended = true
		case <-time.After(200 * time.Millisecond):
		}
	}
	if !ended {
		select {
		case <-done:
		case <-time.After(time.Until(testWaitDeadline(t))):
			t.Fatal("following did not end with its deadline")
		}
	}
	if !strings.Contains(followed.String(), "view followed "+id) || strings.Contains(followed.String(), "view info "+id) {
		t.Fatalf("following printed:\n%s", followed.String())
	}
}

func TestLogsViewSelectionDefaults(t *testing.T) {
	now := time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)
	selection, err := logsViewSelection("", nil, "", "", "", "", now)
	if err != nil || !selection.IncludeOA || len(selection.Programs) != 0 || strings.Join(selection.Sources, ",") != strings.Join(platformLogSources(), ",") || selection.Since != "2026-11-23T11:00:00Z" || selection.Until != "" {
		t.Fatalf("plain: %+v %v", selection, err)
	}
	selection, err = logsViewSelection(`C:\Apps\notes.exe`, nil, "error", "", "", "", now)
	if err != nil || !selection.IncludeOA || len(selection.Sources) != 0 || selection.MinLevel == nil || *selection.MinLevel != 8 {
		t.Fatalf("app: %+v %v", selection, err)
	}
	selection, err = logsViewSelection("", []string{"windows/system"}, "", "", "", "", now)
	if err != nil || selection.IncludeOA || strings.Join(selection.Sources, ",") != "windows/system" {
		t.Fatalf("source: %+v %v", selection, err)
	}
	if _, err := logsViewSelection("", nil, "loud", "", "", "", now); err == nil {
		t.Fatal("a bad level was accepted")
	}
	var help bytes.Buffer
	if err := logsCommand([]string{"--help"}, &help, io.Discard); err != nil || !strings.Contains(help.String(), "--source ID") || !strings.Contains(help.String(), "--text TEXT") {
		t.Fatalf("help: %v %q", err, help.String())
	}
}
