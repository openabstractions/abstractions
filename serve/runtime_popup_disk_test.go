package main

import (
	"io"
	"log"
	"log/slog"
	"path/filepath"
	"testing"

	wire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
)

// At the runtime's default keep level, WARN, a popup's INFO records still
// reach the disk through the runtime's own slog writer, each with its own
// fields.
func TestRuntimePopupRecordsReachDiskAtDefaultKeep(t *testing.T) {
	savedOutput, savedFlags, savedSlog := log.Writer(), log.Flags(), slog.Default()
	t.Cleanup(func() { log.SetOutput(savedOutput); log.SetFlags(savedFlags); slog.SetDefault(savedSlog) })
	out, closer, err := runtimeLogSink(filepath.Join(t.TempDir(), "logs", "records.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closer.Close() })
	stop, err := useRuntimeDiagnostics(out)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	useRuntimeCrashLog(out, io.Discard)
	slog.Info("asks.popup.shown", "question.id", "q1", "popup.heading", "Allow Claude?")
	slog.Info("asks.popup.shown", "question.id", "q2", "popup.heading", "Allow Codex?")
	slog.Info("asks.popup.resolved", "question.id", "q1", "popup.outcome", "allowed once")
	slog.Info("an ordinary INFO line")
	sink := out.(*logstore.FileSink)
	if err := sink.Flush(); err != nil {
		t.Fatal(err)
	}
	var got []string
	for cursor := ""; ; {
		scan, err := sink.ScanApplicationHistory(cursor)
		if err != nil || scan.Outcome != wire.PageOutcomePage {
			t.Fatalf("scan: %+v %v", scan.Outcome, err)
		}
		for _, row := range scan.Rows {
			got = append(got, row.Record.Msg+" "+row.Record.Attrs["question.id"])
		}
		if scan.AtEnd {
			break
		}
		cursor = scan.Next
	}
	want := []string{"asks.popup.shown q1", "asks.popup.shown q2", "asks.popup.resolved q1"}
	if len(got) != len(want) {
		t.Fatalf("disk rows %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("disk rows %q, want %q", got, want)
		}
	}
}
