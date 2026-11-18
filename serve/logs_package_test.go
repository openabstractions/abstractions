package main

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/client"

	logwire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
)

// `openabstractions logs package` saves a debug package of this program's own
// records from the runtime's package@1, served by the runtime host with the
// shipped rights gating (LOG-K5).
func TestLogsPackageSavesTheProgramsOwnRecords(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	options, raw, _ := memoryRuntime(t, ctx, nil)
	log, err := fixtureMachine(t, options.Endpoint).ResolveLoggingSink(ctx, client.Requirements{})
	if err != nil {
		t.Fatal(err)
	}
	id := fmt.Sprintf("%d", time.Now().UnixNano())
	if err := log.WithContext(ctx).Write(logRecord(int64(logstore.LevelWarn), "packaged warning "+id, map[string]string{"password": "hunter2-correct-horse"})); err != nil {
		t.Fatal(err)
	}
	if err := log.WithContext(ctx).Write(logRecord(int64(logstore.LevelInfo), "packaged info "+id, nil)); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if raw.TierStats().Applications != nil && len(raw.ReadMemory(logstore.MemoryQuery{Limit: 256}).Records) >= 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("records never reached the ring")
		}
	}
	raw.Flush()
	out := filepath.Join(t.TempDir(), "package.zip")
	var printed bytes.Buffer
	if err := logsPackageCommand(append(append([]string{"--endpoint", options.Endpoint}, runtimeProgramArgs(t)...), "--out", out, "--source", "none/source", "--timeout", "60s"), &printed, io.Discard); err != nil {
		t.Fatalf("logs package: %v\n%s", err, printed.String())
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	var records, manifest []byte
	for _, f := range z.File {
		r, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(r)
		r.Close()
		switch f.Name {
		case "records.ndjson":
			records = b
		case "manifest.json":
			manifest = b
		}
	}
	if !bytes.Contains(records, []byte("packaged warning "+id)) || !bytes.Contains(records, []byte("packaged info "+id)) {
		t.Fatalf("records.ndjson lacks the program's records:\n%s", records)
	}
	if bytes.Contains(records, []byte("hunter2")) {
		t.Fatal("the package holds a secret")
	}
	decoded, err := logwire.DecodePackageManifest(manifest)
	if err != nil || len(decoded.Sources) != 1 || decoded.Sources[0].State != logwire.PackageItemStateRefused {
		t.Fatalf("manifest %+v %v", decoded, err)
	}
	if !strings.Contains(printed.String(), "Saved ") {
		t.Fatalf("output %q", printed.String())
	}
	// An existing file is never replaced.
	if err := logsPackageCommand(append(append([]string{"--endpoint", options.Endpoint}, runtimeProgramArgs(t)...), "--out", out, "--timeout", "10s"), io.Discard, io.Discard); err == nil {
		t.Fatal("an existing file was replaced")
	}
}

func TestLogsPackageRefusesAWindowOverSevenDays(t *testing.T) {
	var diagnostics bytes.Buffer
	now := time.Now().UTC()
	err := logsPackageCommand([]string{"--since", now.Add(-8 * 24 * time.Hour).Format(time.RFC3339), "--until", now.Format(time.RFC3339)}, io.Discard, &diagnostics)
	if err == nil || !strings.Contains(diagnostics.String()+err.Error(), "7 days") {
		t.Fatalf("err %v, diagnostics %q", err, diagnostics.String())
	}
	var help bytes.Buffer
	if err := logsCommand([]string{"package", "--help"}, &help, io.Discard); err != nil || !strings.Contains(help.String(), "logs package") {
		t.Fatalf("help: %v %q", err, help.String())
	}
}
