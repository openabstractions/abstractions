package main

import (
	"context"
	"encoding/json"
	"fmt"
	logwire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/openabstractions/abstraction-facade/go-core/crashoutput"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	"github.com/openabstractions/abstractions/serve/internal/runtimehost"
)

// crashSupervisedChild stands in for a supervised runtime (TestMain): the
// first run captures its crash output and panics on a goroutine once ready;
// the run given --crash-report writes that report to its log, as the
// runtime does once its store is open, then serves until stdin closes. Each
// run records its command line and environment.
func crashSupervisedChild(dir string, args []string) {
	seen, err := json.Marshal(map[string]any{"args": os.Args, "env": os.Environ()})
	if err != nil {
		os.Exit(15)
	}
	if os.WriteFile(filepath.Join(dir, fmt.Sprintf("launch-%d.json", os.Getpid())), seen, 0o600) != nil {
		os.Exit(16)
	}
	var output, report string
	for i := 0; i+1 < len(args); i += 2 {
		switch args[i] {
		case "--crash-output":
			output = args[i+1]
		case "--crash-report":
			report = args[i+1]
		}
	}
	if report == "" {
		if err := crashoutput.CaptureCrashOutput(output); err != nil {
			os.Exit(7)
		}
		fmt.Print("READY 1\n")
		crashOnGoroutine()
	}
	self, err := testProgramPath()
	if err != nil {
		os.Exit(8)
	}
	maxUse := int64(16 << 20)
	sink, err := logstore.OpenTieredFileSink(filepath.Join(dir, "records.jsonl"), logstore.ResolvedLogsRetention{MaxUse: &maxUse}, logstore.TierPolicy{})
	if err != nil {
		os.Exit(9)
	}
	emitter, err := programLogEmitter(self)
	if err != nil {
		os.Exit(10)
	}
	out, err := logstore.WithEmitter(sink, emitter)
	if err != nil {
		os.Exit(11)
	}
	r, err := readRuntimeCrashReport(report)
	if err != nil {
		os.Exit(12)
	}
	deliverRuntimeCrashReport(out, r, func(error) { os.Exit(12) })
	if sink.Close() != nil {
		os.Exit(13)
	}
	if os.WriteFile(filepath.Join(dir, "delivered"), nil, 0o600) != nil {
		os.Exit(14)
	}
	fmt.Print("READY 1\n")
	//unchecked: stdin EOF is the stop request
	io.Copy(io.Discard, os.Stdin)
	os.Exit(0)
}

// The supervisor restarts a runtime that crashed on a goroutine, and the
// restarted run has the crash, with its stack and exit code, in the
// runtime's log within 5 s of that restart (designs/0.9.0/logging.md L5).
// Neither run's command line or environment names a crash file: the
// supervisor passes both on inherited handles (rulings 2026-11-23, 6).
func TestSupervisorRestartWritesTheRuntimeCrash(t *testing.T) {
	dir := t.TempDir()
	crashDir := filepath.Join(dir, "crash")
	crash := newRuntimeCrashFiles(crashDir, t.Logf)
	var restarted time.Time
	launches := 0
	plan := hostPlan{
		start: func(ctx context.Context) (runtimeChild, error) {
			launches++
			if launches == 2 {
				restarted = time.Now()
			}
			args, handles := crash.launch()
			defer handles.close()
			o := runtimehost.Options{Executable: os.Args[0], Args: append([]string{"crash-supervised", dir}, args...),
				Inherit: handles.inherit(), StartupTimeout: 20 * time.Second, ForceTimeout: hostTestForceTimeout}
			return runtimehost.Start(ctx, o)
		},
		crash:  crash,
		delays: []time.Duration{10 * time.Millisecond, 10 * time.Millisecond},
		logf:   t.Logf,
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- plan.run(ctx) }()
	deadline := time.Now().Add(60 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(dir, "delivered")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatal("the restarted run did not write the crash")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if took := time.Since(restarted); took > 5*time.Second {
		t.Errorf("the crash reached the log %s after the restart", took)
	} else {
		t.Logf("the crash reached the log %s after the restart", took.Round(time.Millisecond))
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	requireNoCrashPath(t, dir, crashDir)
	maxUse := int64(16 << 20)
	sink, err := logstore.OpenTieredFileSink(filepath.Join(dir, "records.jsonl"), logstore.ResolvedLogsRetention{MaxUse: &maxUse}, logstore.TierPolicy{})
	if err != nil {
		t.Fatal(err)
	}
	defer sink.Close()
	page, err := sink.Read("", 256, 65536)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range page.Records {
		if r.Level == logwire.CrashLevel {
			if r.Attrs["crash.kind"] != "panic" || r.Attrs["crash.exit_code"] != "2" || !strings.Contains(r.Attrs["crash.stack"], "crashOnGoroutine") {
				t.Fatalf("crash record %v", r.Attrs)
			}
			return
		}
	}
	t.Fatalf("no crash record in the persisted log: %d records, outcome %v", len(page.Records), page.Outcome)
}

// requireNoCrashPath fails unless each recorded launch passed its crash
// output and, after the crash, its report as handle values, with no path of
// the crash folder in its command line or environment.
func requireNoCrashPath(t *testing.T, dir, crashDir string) {
	t.Helper()
	launches, _ := filepath.Glob(filepath.Join(dir, "launch-*.json"))
	if len(launches) < 2 {
		t.Fatalf("%d launches recorded, want the crashed run and its restart", len(launches))
	}
	reports := 0
	for _, path := range launches {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var seen struct{ Args, Env []string }
		if err := json.Unmarshal(raw, &seen); err != nil {
			t.Fatal(err)
		}
		for _, v := range append(seen.Args, seen.Env...) {
			if strings.Contains(strings.ToLower(v), strings.ToLower(crashDir)) || strings.HasPrefix(v, crashoutput.CrashOutputVariable+"=") {
				t.Errorf("a launch names a crash file: %q", v)
			}
		}
		flags := seen.Args[6:]
		for i := 0; i+1 < len(flags); i += 2 {
			if flags[i] == "--crash-report" {
				reports++
			}
			if _, err := strconv.ParseUint(flags[i+1], 10, 31); err != nil {
				t.Errorf("%s carries %q, not a handle value", flags[i], flags[i+1])
			}
		}
		if len(flags) < 2 || flags[0] != "--crash-output" {
			t.Errorf("launch flags %q pass no crash output", flags)
		}
	}
	if reports == 0 {
		t.Error("no launch was passed the report")
	}
}

// The handle a child receives for its crash output writes and nothing else:
// it neither reads the file nor renames it or clears its delete-on-close,
// and the report's handle only reads (rulings 2026-11-23, 6).
func TestCrashHandlesCarryOnlyTheirAccess(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "crash")
	output, err := privateCrashFile(dir, "output")
	if err != nil {
		t.Fatal(err)
	}
	defer output.Close()
	report, err := privateCrashFile(dir, "report")
	if err != nil {
		t.Fatal(err)
	}
	defer report.Close()
	l := &crashLaunch{}
	defer l.close()
	writeValue, err := l.pass(output, false)
	if err != nil {
		t.Fatal(err)
	}
	readValue, err := l.pass(report, true)
	if err != nil {
		t.Fatal(err)
	}
	handle := func(value string) windows.Handle {
		n, err := strconv.ParseUint(value, 10, 31)
		if err != nil {
			t.Fatal(err)
		}
		return windows.Handle(n)
	}
	w, r := handle(writeValue), handle(readValue)
	var n uint32
	if err := windows.WriteFile(w, []byte("panic: x\n"), &n, nil); err != nil {
		t.Fatalf("the crash output handle does not write: %v", err)
	}
	buf := make([]byte, 16)
	if err := windows.ReadFile(w, buf, &n, nil); err == nil {
		t.Error("the crash output handle reads")
	}
	keep := struct{ DeleteFile bool }{false}
	if err := windows.SetFileInformationByHandle(w, windows.FileDispositionInfo, (*byte)(unsafe.Pointer(&keep)), uint32(unsafe.Sizeof(keep))); err == nil {
		t.Error("the crash output handle changes the file's deletion")
	}
	if err := windows.WriteFile(r, []byte("x"), &n, nil); err == nil {
		t.Error("the report handle writes")
	}
	if err := windows.ReadFile(r, buf, &n, nil); err != nil {
		t.Errorf("the report handle does not read: %v", err)
	}
}
