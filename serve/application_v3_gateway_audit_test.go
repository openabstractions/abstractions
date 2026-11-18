package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
)

func TestApplicationV3GatewayAuditLongRecordReadback(t *testing.T) {
	sink, closeSink, err := runtimeLogSink(filepath.Join(t.TempDir(), "records.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer closeSink.Close()
	raw := sink.(*logstore.FileSink)
	if raw.MaxLine == 65536 {
		t.Fatal("audit changed the ordinary sink cap")
	}
	write, check, err := applicationV3AuditWriter(raw, func(err error) { t.Error(err) })
	if err != nil {
		t.Fatal(err)
	}
	program := `C:\` + strings.Repeat(`segment\`, 600) + "application.exe"
	record := appmodel.CallRecord{Subject: program, Application: "fixture", Instance: "instance", Command: "note.read", Outcome: "applied", ArgumentsDigest: "sha256:" + strings.Repeat("a", 64), ResultDigest: "sha256:" + strings.Repeat("b", 64)}
	if err = check(record, program); err != nil {
		t.Fatal(err)
	}
	if err = write(context.Background(), record, program); err != nil {
		t.Fatal(err)
	}
	history, err := raw.ScanApplicationHistory("")
	if err != nil || len(history.Rows) != 1 {
		t.Fatalf("history %+v %v", history, err)
	}
	row := history.Rows[0]
	got, err := appmodel.DecodeCallRecord([]byte(row.Record.Attrs["call_record"]))
	if err != nil || !reflect.DeepEqual(got, &record) || row.Record.Attrs["regarding"] != program || row.Record.Attrs["logging.truncated"] != "" || row.Emitter == nil {
		t.Fatalf("audit changed: %+v %v", row, err)
	}
	// Legacy native string members are not all bounded. Preserve that concrete
	// acceptance limit rather than silently shrinking a successful audit write.
	record.IdempotencyKey = strings.Repeat("x", applicationV3AuditPhysicalCap)
	if err = check(record, program); !errors.Is(err, logstore.ErrLineCap) {
		t.Fatalf("oversize preflight: %v", err)
	}
	if err = write(context.Background(), record, program); !errors.Is(err, logstore.ErrLineCap) {
		t.Fatalf("oversize write: %v", err)
	}
	history, err = raw.ScanApplicationHistory("")
	if err != nil || len(history.Rows) != 1 {
		t.Fatal("oversize audit appended a partial record")
	}
}

func applicationV3ReadPhysicalAudit(t *testing.T, path string) (appmodel.CallRecord, logstore.Emitter) {
	t.Helper()
	rows := applicationV3ReadPhysicalAudits(t, path)
	if len(rows) != 1 {
		t.Fatalf("physical audit count: %d", len(rows))
	}
	return rows[0].record, rows[0].emitter
}

type applicationV3PhysicalAudit struct {
	record  appmodel.CallRecord
	emitter logstore.Emitter
}

func applicationV3ReadPhysicalAudits(t *testing.T, path string) []applicationV3PhysicalAudit {
	t.Helper()
	raw := storedLogBytes(t, path)
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	var rows []applicationV3PhysicalAudit
	for {
		var fields struct {
			Attrs   map[string]string `json:"attrs"`
			Emitter logstore.Emitter  `json:"_oa_emitter"`
		}
		if err := decoder.Decode(&fields); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		record, err := appmodel.DecodeCallRecord([]byte(fields.Attrs["call_record"]))
		if err != nil {
			t.Fatal(err)
		}
		rows = append(rows, applicationV3PhysicalAudit{*record, fields.Emitter})
	}
	return rows
}

// storedLogBytes reads the rows a runtime log store holds: the gzip
// segments of its history folder in position order, then any plain file.
func storedLogBytes(t *testing.T, path string) []byte {
	t.Helper()
	out, err := readStoredLog(path)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// readStoredLog returns what it could read with the first error; a store
// appending a member meanwhile ends the newest segment early.
func readStoredLog(path string) ([]byte, error) {
	segments, err := filepath.Glob(filepath.Join(path+".history", "*.jsonl*"))
	if err != nil {
		return nil, err
	}
	sort.Strings(segments)
	if _, err := os.Stat(path); err == nil {
		segments = append(segments, path)
	}
	var out []byte
	for _, segment := range segments {
		raw, err := readLogFile(segment)
		out = append(out, raw...)
		if err != nil {
			return out, err
		}
	}
	return out, nil
}

// readLogFile reads one stored log file, decompressing a gzip segment.
func readLogFile(path string) ([]byte, error) {
	raw, err := os.ReadFile(path)
	if err != nil || !strings.HasSuffix(path, ".gz") || len(raw) == 0 {
		return raw, err
	}
	z, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	return io.ReadAll(z)
}

// The proven caller a command was decided for is the audit row's private
// subject, so ReadAboutCaller returns the row to that caller (LOG-P9).
func TestApplicationV3GatewayAuditStampsTheCaller(t *testing.T) {
	sink, closeSink, err := runtimeLogSink(filepath.Join(t.TempDir(), "records.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer closeSink.Close()
	raw := sink.(*logstore.FileSink)
	write, _, err := applicationV3AuditWriter(raw, func(err error) { t.Error(err) })
	if err != nil {
		t.Fatal(err)
	}
	caller := filepath.Join(t.TempDir(), "agent.exe")
	application := filepath.Join(t.TempDir(), "application.exe")
	record := appmodel.CallRecord{Subject: caller, Application: "fixture", Instance: "instance", Command: "note.read", Outcome: "applied", ArgumentsDigest: "sha256:" + strings.Repeat("a", 64), ResultDigest: "sha256:" + strings.Repeat("b", 64)}
	if err = write(context.Background(), record, application); err != nil {
		t.Fatal(err)
	}
	history, err := raw.ScanApplicationHistory("")
	if err != nil || len(history.Rows) != 1 || history.Rows[0].Emitter == nil {
		t.Fatalf("history %+v %v", history, err)
	}
	row := history.Rows[0]
	if !logstore.SameCaller(row.Emitter.Subject, caller) || logstore.SameCaller(row.Emitter.Subject, application) || row.Record.Attrs["regarding"] != application {
		t.Fatalf("audit subject %q regarding %q", row.Emitter.Subject, row.Record.Attrs["regarding"])
	}
	for k := range row.Record.Attrs {
		if strings.HasPrefix(k, "_oa") {
			t.Fatalf("private stamp in public record: %v", row.Record.Attrs)
		}
	}
}
