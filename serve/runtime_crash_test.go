package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	logwire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
	"log"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go-core/crashoutput"
	facadewire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	identity "github.com/openabstractions/abstraction-identity"

	wire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
)

// crashChildVariable selects crashChild's act: goroutine (an unrecovered
// panic on another goroutine), fatal (a stack overflow, a fatal runtime
// error) or report (read the inherited crash report and print it).
const crashChildVariable = "OA_TEST_CRASH_CHILD"

// crashReportVariable carries the report handle's value to a report child.
const crashReportVariable = "OA_TEST_CRASH_REPORT"

func crashOnGoroutine() {
	go func() { panic("forced crash on a goroutine") }()
	// The panic ends the process; main never returns first.
	time.Sleep(time.Minute)
}

func crashWithFatalError(depth int) int {
	var pad [256]byte
	return crashWithFatalError(depth+1) + int(pad[depth%256])
}

// crashChild sends this process's crash output to the inherited handle the
// supervisor passed and crashes as mode says, or prints the report it was
// passed.
func crashChild(mode string) {
	if mode == "report" {
		r, err := readRuntimeCrashReport(os.Getenv(crashReportVariable))
		if err != nil || r == nil {
			fmt.Fprintln(os.Stderr, "report child:", err)
			os.Exit(6)
		}
		//unchecked: the parent decodes what arrives
		json.NewEncoder(os.Stdout).Encode(r)
		os.Exit(0)
	}
	if err := crashoutput.CrashOutputFromEnvironment(); err != nil {
		os.Exit(7)
	}
	switch mode {
	case "goroutine":
		crashOnGoroutine()
	case "fatal":
		debug.SetMaxStack(64 << 10)
		crashWithFatalError(0)
	}
	os.Exit(0)
}

// crashChildRun runs a crashing child given the crash output handle's value
// in the variable, as the provider supervisor passes it.
func crashChildRun(t *testing.T, mode, output string, l *crashLaunch) (pid int, exit error) {
	t.Helper()
	c := exec.Command(os.Args[0], "-test.run=^$")
	c.Env = append(os.Environ(), crashChildVariable+"="+mode, crashoutput.CrashOutputVariable+"="+output)
	l.command(c)
	var stderr bytes.Buffer
	c.Stderr = &stderr
	err := c.Run()
	l.close()
	if err == nil {
		t.Fatalf("the %s child did not crash", mode)
	}
	return c.Process.Pid, err
}

// crashReportThroughChild has a child read the report the launch passes it,
// as the runtime does, and answers what the child read.
func crashReportThroughChild(t *testing.T, args []string, l *crashLaunch) *runtimeCrashReport {
	t.Helper()
	if len(args) != 4 || args[2] != "--crash-report" {
		t.Fatalf("launch flags %q name no report", args)
	}
	c := exec.Command(os.Args[0], "-test.run=^$")
	c.Env = append(os.Environ(), crashChildVariable+"=report", crashReportVariable+"="+args[3])
	l.command(c)
	var stderr bytes.Buffer
	c.Stderr = &stderr
	out, err := c.Output()
	l.close()
	if err != nil {
		t.Fatalf("report child: %v: %s", err, stderr.String())
	}
	var r runtimeCrashReport
	if err := json.Unmarshal(out, &r); err != nil {
		t.Fatal(err)
	}
	return &r
}

// requireHandleFlags fails unless every crash flag's value is a handle value
// and the crash folder holds nothing another process opens by name.
func requireHandleFlags(t *testing.T, dir string, args []string) {
	t.Helper()
	for i := 0; i+1 < len(args); i += 2 {
		if _, err := strconv.ParseUint(args[i+1], 10, 31); err != nil || strings.ContainsAny(args[i+1], `/\:.`) {
			t.Fatalf("%s carries %q, not a handle value", args[i], args[i+1])
		}
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if _, err := os.ReadFile(filepath.Join(dir, e.Name())); err == nil {
			t.Errorf("crash file %s opens by name", e.Name())
		}
	}
}

func crashTestStore(t *testing.T) *logstore.FileSink {
	t.Helper()
	maxUse := int64(16 << 20)
	sink, err := logstore.OpenTieredFileSink(filepath.Join(t.TempDir(), "records.jsonl"), logstore.ResolvedLogsRetention{MaxUse: &maxUse},
		logstore.TierPolicy{Report: func(err error) { t.Errorf("store: %v", err) }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sink.Close() })
	return sink
}

// crashRecordOf finds image's crash record in the memory rings.
func crashRecordOf(t *testing.T, sink *logstore.FileSink, image string, level logstore.Level) (wire.Record, logstore.Emitter) {
	t.Helper()
	page := sink.ReadMemory(logstore.MemoryQuery{Limit: 256, Select: func(e logstore.Emitter) bool { return identity.SameSubjectProgram(e.Program, image) }})
	for _, r := range page.Records {
		if r.Record.Level == int64(level) && r.Record.Attrs["crash.kind"] != "" {
			return r.Record, r.Emitter
		}
	}
	t.Fatalf("no record at %v from %s in %d records", level, image, len(page.Records))
	return wire.Record{}, logstore.Emitter{}
}

func selfCrashLog(t *testing.T) (string, *logstore.FileSink, logstore.Sink) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	sink := crashTestStore(t)
	emitter, err := programLogEmitter(self)
	if err != nil {
		t.Fatal(err)
	}
	out, err := logstore.WithEmitter(sink, emitter)
	if err != nil {
		t.Fatal(err)
	}
	return self, sink, out
}

// A Go fatal error or an unrecovered panic on any goroutine of the runtime
// reaches the supervisor's private crash output file; the report it keeps
// in memory reaches the next run on an inherited handle, and that run writes
// the crash to the runtime's log at ERROR+4 (LOG-S18). Every crash flag
// carries a handle value and never a path (rulings 2026-11-23, 6).
func TestRuntimeCrashOutputReachesTheNextRunsLog(t *testing.T) {
	for _, c := range []struct{ mode, kind, frame string }{
		{"goroutine", "panic", "crashOnGoroutine"},
		{"fatal", "fatal", "crashWithFatalError"},
	} {
		t.Run(c.mode, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "crash")
			files := newRuntimeCrashFiles(dir, t.Logf)
			first, l := files.launch()
			if len(first) != 2 || first[0] != "--crash-output" {
				t.Fatalf("first launch flags %q", first)
			}
			requireHandleFlags(t, dir, first)
			pid, exit := crashChildRun(t, c.mode, first[1], l)
			files.collect(pid, exit)
			next, l := files.launch()
			requireHandleFlags(t, dir, next)
			r := crashReportThroughChild(t, next, l)
			again, l := files.launch()
			if len(again) != 4 {
				t.Fatalf("a report no launch read ready with is not passed again: %q", again)
			}
			l.close()
			_, sink, out := selfCrashLog(t)
			deliverRuntimeCrashReport(out, r, func(err error) { t.Error(err) })
			self, _ := os.Executable()
			record, _ := crashRecordOf(t, sink, self, logstore.Level(logwire.CrashLevel))
			a := record.Attrs
			var coded interface{ ExitCode() int }
			if !errors.As(exit, &coded) {
				t.Fatal(exit)
			}
			if record.Msg != "crash" || a["crash.kind"] != c.kind || a["crash.source"] != "supervisor" || a["crash.exit_code"] != itoa(coded.ExitCode()) || a["crash.pid"] != itoa(pid) {
				t.Errorf("crash record %q %v", record.Msg, a)
			}
			if !strings.Contains(a["crash.stack"], c.frame) {
				t.Errorf("the stack does not name %s:\n%s", c.frame, a["crash.stack"])
			}
			files.started()
			after, l := files.launch()
			l.close()
			if len(after) != 2 {
				t.Errorf("a report is passed after a launch read ready: %q", after)
			}
			files.collect(0, nil)
			if entries, _ := os.ReadDir(dir); len(entries) != 0 {
				t.Errorf("crash files left behind: %v", entries)
			}
		})
	}
}

func itoa(n int) string { return strconv.Itoa(n) }

// A crash output as large as the supervisor reads, written as a Go fatal
// error writes it, survives the report; a path is refused where a handle
// value belongs; the report and crash output files a supervisor of the path
// form left are removed unread.
func TestRuntimeCrashReportKeepsALargeTracebackAndRemovesEarlierCrashFilesUnread(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "crash")
	files := newRuntimeCrashFiles(dir, t.Logf)
	_, l := files.launch()
	l.close()
	var b strings.Builder
	b.WriteString("fatal error: concurrent map writes\n\n")
	for b.Len() < crashOutputBytes {
		b.WriteString("goroutine 7 [running]:\n\tmain.crashOnGoroutine()\n\t\tC:/x/main.go:12 +0x1d \xff\n")
	}
	if _, err := files.output.WriteString(b.String()); err != nil {
		t.Fatal(err)
	}
	files.collect(4242, nil)
	args, l := files.launch()
	r := crashReportThroughChild(t, args, l)
	self, sink, out := selfCrashLog(t)
	deliverRuntimeCrashReport(out, r, func(err error) { t.Error(err) })
	record, _ := crashRecordOf(t, sink, self, logstore.Level(logwire.CrashLevel))
	if record.Attrs["crash.kind"] != "fatal" || record.Attrs["crash.value"] != "concurrent map writes" || record.Attrs["crash.stack.truncated"] != "true" || record.Attrs["crash.pid"] != "4242" {
		t.Fatalf("large crash record %v", map[string]string{"kind": record.Attrs["crash.kind"], "value": record.Attrs["crash.value"], "truncated": record.Attrs["crash.stack.truncated"], "pid": record.Attrs["crash.pid"]})
	}
	files.collect(0, nil)

	legacy := filepath.Join(dir, "runtime-1.report")
	if _, err := readRuntimeCrashReport(legacy); err == nil {
		t.Error("a report path was read")
	}
	if err := crashoutput.CaptureCrashOutput(filepath.Join(dir, "runtime-1.out")); err == nil {
		t.Error("a crash output path was accepted")
	}
	raw, err := json.Marshal(runtimeCrashReport{PID: 99, Output: "panic: left by an earlier supervisor\n"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacy, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "runtime-2.out"), []byte("panic: never read\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A report file in the crash folder may be planted by another process of
	// the account, at any start: it is removed unread and passed to no launch.
	later := newRuntimeCrashFiles(dir, t.Logf)
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("an earlier supervisor's files are left: %v", entries)
	}
	if later.pending != nil {
		t.Error("a report file found in the crash folder was read")
	}
	args, l = later.launch()
	l.close()
	if len(args) != 2 || args[0] != "--crash-output" {
		t.Errorf("a report file found in the crash folder reached a launch: %q", args)
	}
	later.collect(0, nil)
}

// A provider's crash reaches the supervisor's private file through the
// inherited handle the variable names, and is written under the provider's
// program, which the runtime launched, at ERROR+4.
func TestProviderCrashIsWrittenUnderTheProvider(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	sink := crashTestStore(t)
	p := &runtimeProviders{dir: filepath.Join(t.TempDir(), "providers")}
	p.useCrashRecords(providerCrashRecorder(sink, func(err error) { t.Error(err) }))
	l := &crashLaunch{}
	output, value, err := p.providerCrashOutput(l)
	if err != nil || output == nil {
		t.Fatalf("provider crash output: %v", err)
	}
	defer output.Close()
	requireHandleFlags(t, providerCrashFolder(p.dir), []string{crashoutput.CrashOutputVariable, value})
	pid, exit := crashChildRun(t, "goroutine", value, l)
	var coded interface{ ExitCode() int }
	if !errors.As(exit, &coded) {
		t.Fatal(exit)
	}
	p.providerCrashed(self, output, pid, coded.ExitCode())
	record, emitter := crashRecordOf(t, sink, self, logstore.Level(logwire.CrashLevel))
	if !identity.SameSubjectProgram(emitter.Program, self) || record.Attrs["crash.kind"] != "panic" || !strings.Contains(record.Attrs["crash.stack"], "crashOnGoroutine") {
		t.Fatalf("provider crash %v %v", emitter, record.Attrs)
	}
	// An exit that wrote nothing writes no record.
	unused := &crashLaunch{}
	empty, _, err := p.providerCrashOutput(unused)
	unused.close()
	if err != nil {
		t.Fatal(err)
	}
	defer empty.Close()
	p.providerCrashed(self, empty, pid, 0)
	page := sink.ReadMemory(logstore.MemoryQuery{Limit: 256, Select: func(e logstore.Emitter) bool { return identity.SameSubjectProgram(e.Program, self) }})
	if len(page.Records) != 1 {
		t.Errorf("%d records, want the one crash", len(page.Records))
	}
}

type panickingReporter struct{}

func (panickingReporter) Report(wire.Crash) (wire.CrashOutcome, error) { panic("handler broke") }

// A generated dispatcher in the runtime that recovers a handler panic writes
// it to the runtime's own log as one ERROR record with the crash attributes;
// other slog records stay host log lines (LOG-S18).
func TestRuntimeDispatcherPanicIsAnErrorRecord(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	sink := crashTestStore(t)
	emitter, err := programLogEmitter(self)
	if err != nil {
		t.Fatal(err)
	}
	out, err := logstore.WithEmitter(sink, emitter)
	if err != nil {
		t.Fatal(err)
	}
	before, writer, flags := slog.Default(), log.Writer(), log.Flags()
	defer func() { slog.SetDefault(before); log.SetOutput(writer); log.SetFlags(flags) }()
	var host bytes.Buffer
	useRuntimeCrashLog(out, &host)
	if log.Writer() != writer {
		t.Error("the runtime's log.Printf lines changed their writer")
	}
	slog.Info("plain line", "k", "v")
	if !strings.Contains(host.String(), "INFO plain line k=v") {
		t.Errorf("host line %q", host.String())
	}
	_, err = wire.NewCrashReporterClient(&wire.CrashReporterDispatcher{Handler: panickingReporter{}}).Report(wire.Crash{Kind: "panic", Stack: "s"})
	var se *wire.ServiceError
	if !errors.As(err, &se) || se.Code != wire.ServiceErrorCodeInternal {
		t.Fatalf("dispatcher reply %v", err)
	}
	// The dispatcher hands the panic to slog on its own goroutine.
	var record wire.Record
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		page := sink.ReadMemory(logstore.MemoryQuery{Limit: 256, Select: func(e logstore.Emitter) bool { return identity.SameSubjectProgram(e.Program, self) }})
		if len(page.Records) > 0 {
			record = page.Records[0].Record
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no dispatcher panic record")
		}
	}
	a := record.Attrs
	if record.Msg != "handler panic" || a["crash.source"] != "dispatcher" || a["crash.service"] != "abstraction.logging/crash@1" || a["crash.method"] != "Report" ||
		a["crash.value"] != "handler broke" || !strings.Contains(a["crash.stack"], "panickingReporter") {
		t.Fatalf("dispatcher panic record %q %v", record.Msg, a)
	}
}

// The provider supervisor passes a launched provider's crash output as an
// inherited handle whose value the variable carries, with no path in the
// provider's command line or environment, and a provider's goroutine panic
// is written under the provider's program at ERROR+4.
func TestProviderSupervisorPassesTheCrashOutputAsAHandle(t *testing.T) {
	program := copyTestBinary(t, "oa-fixture-provider")
	pidDir := t.TempDir()
	sink := crashTestStore(t)
	p := &runtimeProviders{dir: filepath.Join(t.TempDir(), providersDir), report: func(err error) { t.Log(err) },
		supervisors: map[string]*providerSupervisor{}, changes: make(chan struct{}), mediated: map[string]mediatedProvider{},
		timing: providerTiming{probeWaiting: 50 * time.Millisecond, probeReady: time.Second, backoffFirst: 10 * time.Millisecond,
			backoffMax: 20 * time.Millisecond, stable: time.Minute, probeBudget: time.Second, inventoryBudget: time.Second,
			startFailures: 1, startRetry: time.Minute}}
	p.useCrashRecords(providerCrashRecorder(sink, func(err error) { t.Error(err) }))
	const name = "crashes"
	f := providerFile{Declaration: providerDeclaration{Name: name, Program: program, Endpoint: name, Transport: transportNative,
		Arguments:  []string{providerFixtureArg, "crash-goroutine", providerEndpointToken, pidDir},
		Activation: facadewire.ActivationOnDemand.String()}}
	s := newFixtureProviderSupervisor(t, p, f)
	p.supervisors[name] = s
	s.start()
	defer s.halt()
	p.awaitReady(t.Context(), func() (*providerSupervisor, string) { return s, "" })
	var record wire.Record
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		page := sink.ReadMemory(logstore.MemoryQuery{Limit: 256, Select: func(e logstore.Emitter) bool { return identity.SameSubjectProgram(e.Program, program) }})
		if len(page.Records) > 0 {
			record = page.Records[0].Record
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no crash record under the provider's program")
		}
	}
	if record.Level != logwire.CrashLevel || record.Attrs["crash.kind"] != "panic" || record.Attrs["crash.exit_code"] != "2" || !strings.Contains(record.Attrs["crash.stack"], "crashOnGoroutine") {
		t.Fatalf("provider crash record %v", record.Attrs)
	}
	raw, err := os.ReadFile(filepath.Join(pidDir, "launch.json"))
	if err != nil {
		t.Fatal(err)
	}
	var seen struct{ Args, Env []string }
	if err := json.Unmarshal(raw, &seen); err != nil {
		t.Fatal(err)
	}
	crashDir := providerCrashFolder(p.dir)
	value := ""
	for _, v := range append(seen.Args, seen.Env...) {
		if strings.Contains(strings.ToLower(v), strings.ToLower(crashDir)) {
			t.Errorf("the provider's launch names a crash file: %q", v)
		}
		if after, ok := strings.CutPrefix(v, crashoutput.CrashOutputVariable+"="); ok {
			value = after
		}
	}
	if _, err := strconv.ParseUint(value, 10, 31); err != nil {
		t.Errorf("%s carries %q, not a handle value", crashoutput.CrashOutputVariable, value)
	}
	s.halt()
	if entries, _ := os.ReadDir(crashDir); len(entries) > 0 {
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), "crash-") {
				t.Errorf("crash file left behind: %s", e.Name())
			}
		}
	}
}

// A link or junction in the runtime crash folder's place is never followed:
// the supervisor removes nothing behind it and creates no crash file there,
// and the launch runs with no crash flags.
func TestRuntimeCrashFolderNeverFollowsALink(t *testing.T) {
	state := t.TempDir()
	target := t.TempDir()
	planted := filepath.Join(target, "runtime-1.report")
	if err := os.WriteFile(planted, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(state, "crash")
	if err := os.Symlink(target, link); err != nil {
		// Windows without the symbolic link privilege: a junction.
		if goruntime.GOOS != "windows" {
			t.Skipf("no symbolic link here: %v", err)
		}
		if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
			t.Skipf("no junction here: %v %s", err, out)
		}
	}
	defer os.Remove(link)
	files := newRuntimeCrashFiles(link, t.Logf)
	if _, err := os.Stat(planted); err != nil {
		t.Fatalf("a file behind the link went: %v", err)
	}
	args, l := files.launch()
	l.close()
	if len(args) != 0 {
		t.Errorf("a launch through a link passes crash files: %q", args)
	}
	if entries, _ := os.ReadDir(target); len(entries) != 1 {
		t.Errorf("files made behind the link: %v", entries)
	}
	files.collect(0, nil)
}
