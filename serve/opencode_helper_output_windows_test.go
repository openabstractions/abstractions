package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-facade/go/supervision"

	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
)

// A chat helper's standard error reaches the logging service as records of
// the OpenCode launcher, one per line, naming the helper program, its process
// and the stream. The service redacts a credential on admission (LOG-S19),
// and no log file is written.
func TestAChatHelpersStandardErrorBecomesLauncherRecords(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	options, raw, _ := memoryRuntime(t, ctx, nil)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	output := newBoxChatHelperOutput(ctx, client.New(options.Endpoint))
	h := &boxChatHelper{id: "ses_output", ready: make(chan struct{})}
	launch, stop := context.WithTimeout(ctx, 20*time.Second)
	defer stop()
	// The stand-in answers no MCP initialize: its launch fails once its
	// output has ended.
	observed, withdrawn := false, false
	opts := supervision.Options{Executable: self, Dir: dir,
		Args: []string{"-test.run=^TestOpenCodeSupervisedOutputChild$"},
		Env:  append(os.Environ(), "OA_TEST_OPENCODE_OWNED_OUTPUT=1"), ForceTimeout: 5 * time.Second}
	record := func(job *boxChatHelperJob) (func(), error) {
		observed = true
		started := time.Unix(0, job.occurrence.started)
		if !job.contains(job.occurrence.pid, started) || job.contains(job.occurrence.pid, started.Add(time.Second)) {
			return nil, errors.New("the suspended job did not match its exact occurrence")
		}
		if _, err := os.Stat(filepath.Join(dir, "helper-entered")); !errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("the helper ran before its receipt: %w", err)
		}
		if err := os.WriteFile(filepath.Join(dir, "owner-receipt"), nil, 0o600); err != nil {
			return nil, err
		}
		return func() { withdrawn = true }, nil
	}
	launchErr := h.launch(launch, opts, output, record, nil)
	if launchErr == nil {
		h.close()
		t.Fatal("a helper that never initialized was launched")
	}
	if !observed || !withdrawn {
		t.Fatalf("helper receipt published=%v, withdrawn=%v: %v", observed, withdrawn, launchErr)
	}

	var got []logstore.MemoryRecord
	for deadline := time.Now().Add(20 * time.Second); len(got) < 2; time.Sleep(50 * time.Millisecond) {
		got = got[:0]
		for _, r := range raw.ReadMemory(logstore.MemoryQuery{Limit: 256}).Records {
			if r.Record.Attrs["output.stream"] == "stderr" {
				got = append(got, r)
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("helper lines in the ring: %+v", got)
		}
	}
	want := []string{"helper fetch https://[redacted]@example.com/m failed", "second helper line"}
	for i, r := range got {
		pid, _ := strconv.Atoi(r.Record.Attrs["output.pid"])
		if r.Record.Msg != want[i] || r.Record.Attrs["output.program"] != self || pid <= 0 || r.Record.Level != int64(logstore.LevelInfo) {
			t.Errorf("record %d: %+v", i, r.Record)
		}
		// The emitter is the launcher's long path; the runner's temporary
		// folder may be spelled in 8.3 form.
		if !strings.EqualFold(longPath(filepath.Clean(r.Emitter.Program)), longPath(filepath.Clean(self))) {
			t.Errorf("record %d emitter %q, want the launcher %q", i, r.Emitter.Program, self)
		}
		if strings.Contains(r.Record.Msg, "pa55word") {
			t.Errorf("record %d keeps the credential: %q", i, r.Record.Msg)
		}
	}
	roaming, _ := os.UserConfigDir()
	for _, root := range []string{dir, filepath.Join(roaming, "OpenAbstractions", "mcp-gateway")} {
		_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() && strings.HasSuffix(d.Name(), ".log") {
				t.Errorf("log file written: %s", path)
			}
			return nil
		})
	}
}

func TestOpenCodeSupervisedOutputChild(t *testing.T) {
	if os.Getenv("OA_TEST_OPENCODE_OWNED_OUTPUT") != "1" {
		return
	}
	if err := os.WriteFile("helper-entered", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat("owner-receipt"); err != nil {
		t.Fatal("the helper ran before its owner recorded the receipt", err)
	}
	if _, err := bufio.NewReader(os.Stdin).ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	fmt.Fprintln(os.Stderr, "helper fetch https://user:pa55word@example.com/m failed")
	fmt.Fprintln(os.Stderr, "second helper line")
}
