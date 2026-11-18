package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	host "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	logwire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
)

// presenterCrashChildEnv names the state folder of a presenter test run
// (TestPresenterCrashChild); presenterCrashModeEnv says whether that run ends
// in a fatal error, and presenterCrashEndpointEnv names the fixture runtime.
const (
	presenterCrashChildEnv    = "OA_TEST_PRESENTER_CRASH_DIR"
	presenterCrashModeEnv     = "OA_TEST_PRESENTER_CRASH_MODE"
	presenterCrashEndpointEnv = "OA_TEST_PRESENTER_CRASH_ENDPOINT"
)

// presenterFatal is the forced fatal error's line on standard error.
const presenterFatal = "fatal error: sync: unlock of unlocked mutex"

// presenterFatalFrame names the forced fatal error's function in its crash
// output, which holds the stack without the fatal error's own line.
const presenterFatalFrame = "monitor.TestPresenterCrashChild"

// presenterBeforeCrash is the INFO record the presenter test build writes
// before its fatal error: context the crash record's time must follow.
const presenterBeforeCrash = "presenter test build before its crash"

// crashName is the crash output file of session 1, which the tests that call
// the report directly use.
var crashName = presenterCrashOutputName(1)

// sessionCrashName is this process's session's crash output file, the one
// the presenter test build writes and reports.
func sessionCrashName(t *testing.T) string {
	t.Helper()
	session, err := presenterSessionID()
	if err != nil {
		t.Fatal(err)
	}
	return presenterCrashOutputName(session)
}

// TestPresenterCrashChild is the presenter test build: it runs the
// presenter's crash output start against the fixture runtime, as
// runPresenter does once it holds its claim, and in crash mode then ends in a
// Go fatal error.
func TestPresenterCrashChild(t *testing.T) {
	dir := os.Getenv(presenterCrashChildEnv)
	if dir == "" {
		t.Skip("a presenter run of TestPresenterCrashIsReportedAfterTheRestart")
	}
	trustPanelRuntime(t, os.Getenv(presenterCrashEndpointEnv))
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var sink panelLog
	defer sink.close(ctx)
	if err := startPresenterCrashOutput(ctx, dir, sessionCrashName(t), reportPresenterCrash, func(err error) { warnPresenterCrashNotReported(ctx, &sink, err) }); err != nil {
		t.Fatal(err)
	}
	if os.Getenv(presenterCrashModeEnv) == "crash" {
		if err := sink.record(ctx, slog.LevelInfo, presenterBeforeCrash, nil); err != nil {
			t.Fatal(err)
		}
		sink.close(ctx)
		// The crash output's modification time follows the record's arrival.
		time.Sleep(50 * time.Millisecond)
		var mu sync.Mutex
		//lint:ignore SA2001 the forced fatal error of the presenter test build
		mu.Unlock()
	}
}

// presenterCrashRuntime serves a fixture runtime over a tiered store, binds
// the Panel to it and answers the store.
func presenterCrashRuntime(t *testing.T) *logstore.FileSink {
	t.Helper()
	skipWithoutProgramProof(t, "Program proof on macOS needs XPC (ruling 11)")
	sink, err := logstore.OpenTieredFileSink(filepath.Join(t.TempDir(), "logging", "records.jsonl"), logstore.ResolvedLogsRetention{}, logstore.TierPolicy{
		BatchInterval: 20 * time.Millisecond, Report: func(err error) { t.Errorf("store: %v", err) },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sink.Close() })
	panelConfigRuntimeWith(t, func(o *host.Options) { o.Sink = sink })
	return sink
}

// presenterRecords waits up to 10 s until want of this program's records
// match, and answers every match.
func presenterRecords(t *testing.T, sink *logstore.FileSink, want int, match func(logwire.Record) bool) []logwire.Record {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var found []logwire.Record
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		found = nil
		page := sink.ReadMemory(logstore.MemoryQuery{Limit: 256, Select: func(e logstore.Emitter) bool { return identity.SameSubjectProgram(e.Program, self) }})
		for _, r := range page.Records {
			if match(r.Record) {
				found = append(found, r.Record)
			}
		}
		if len(found) >= want || time.Now().After(deadline) {
			return found
		}
	}
}

func isPresenterCrash(r logwire.Record) bool {
	return r.Level == logwire.CrashLevel && r.Attrs["crash.kind"] == "fatal" && strings.Contains(r.Attrs["crash.stack"], presenterFatalFrame)
}

// A presenter that ends in a Go fatal error leaves its output in its state
// folder's crash-output file. The supervisor's restart starts it again; that
// start reports the crash through crash@1 under the presenter's proven
// program, as one record of kind fatal, and empties the file (architect
// ruling 2026-11-24 generated-only, ruling 5).
func TestPresenterCrashIsReportedAfterTheRestart(t *testing.T) {
	sink := presenterCrashRuntime(t)
	dir := filepath.Join(t.TempDir(), "presenter")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	endpoint := os.Getenv("ABSTRACTION_RUNTIME_ENDPOINT")
	run := func(mode string) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestPresenterCrashChild$", "-test.count=1", "-test.v")
		cmd.Env = append(os.Environ(), presenterCrashChildEnv+"="+dir, presenterCrashModeEnv+"="+mode, presenterCrashEndpointEnv+"="+endpoint)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	out, err := run("crash")
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 2 || !strings.Contains(out, presenterFatal) {
		t.Fatalf("the presenter test build did not end in its fatal error: %v\n%s", err, out)
	}
	path := filepath.Join(dir, sessionCrashName(t))
	if kept, err := os.ReadFile(path); err != nil || !strings.Contains(string(kept), presenterFatalFrame) {
		t.Fatalf("crash-output after the crash: %v %q", err, kept)
	}
	written, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	// The restart comes later than the crash, as the supervisor's does.
	time.Sleep(100 * time.Millisecond)
	if out, err := run("start"); err != nil {
		t.Fatalf("the restarted presenter: %v\n%s", err, out)
	}
	crashes := presenterRecords(t, sink, 1, isPresenterCrash)
	if len(crashes) != 1 {
		t.Fatalf("%d crash records of kind fatal under the presenter's program, want 1", len(crashes))
	}
	if a := crashes[0].Attrs; a["crash.source"] != "hook" || a["crash.value"] != "" {
		t.Errorf("crash record %v", a)
	}
	// The record is at the file's modification time, and its context is the
	// presenter's records from before it (ruling 2026-11-24 generated-only-2
	// 6(c), LOG-S18).
	if want := logwire.FormatTimestamp(written.ModTime()); crashes[0].Time != want {
		t.Errorf("crash record time %s, want the file's modification time %s", crashes[0].Time, want)
	}
	presenterCrashContextPrecedes(t, sink, crashes[0])
	if info, err := os.Stat(path); err != nil || info.Size() != 0 {
		t.Fatalf("crash-output after the report: %v, %v", info, err)
	}
	if out, err := run("start"); err != nil {
		t.Fatalf("a third start: %v\n%s", err, out)
	}
	if again := presenterRecords(t, sink, 2, isPresenterCrash); len(again) != 1 {
		t.Errorf("an emptied file was reported again: %d crash records", len(again))
	}
}

// A failing Report leaves the file and writes one WARN record; the next
// start reports the crash through the runtime's crash@1 service.
func TestPresenterCrashReportFailureKeepsTheFile(t *testing.T) {
	store := presenterCrashRuntime(t)
	dir := t.TempDir()
	path := filepath.Join(dir, crashName)
	output := presenterFatal + "\n\ngoroutine 1 [running]:\nmain.main()\n"
	if err := os.WriteFile(path, []byte(output), 0o600); err != nil {
		t.Fatal(err)
	}
	written := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(path, written, written); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var sink panelLog
	refused := errors.New("crash@1 refused the report")
	if err := reportPresenterCrashOutput(ctx, dir, crashName, func(context.Context, logwire.Crash) error { return refused },
		func(err error) { warnPresenterCrashNotReported(ctx, &sink, err) }); err != nil {
		t.Fatal(err)
	}
	sink.close(ctx)
	if kept, err := os.ReadFile(path); err != nil || string(kept) != output {
		t.Fatalf("crash-output after a failed report: %v %q", err, kept)
	}
	warnings := presenterRecords(t, store, 2, func(r logwire.Record) bool { return r.Msg == presenterCrashWarning })
	if len(warnings) != 1 || warnings[0].Level != logwire.LevelWarn || warnings[0].Attrs["error"] != refused.Error() {
		t.Fatalf("WARN records after a failed report: %v", warnings)
	}
	if err := reportPresenterCrashOutput(ctx, dir, crashName, reportPresenterCrash, func(err error) { t.Errorf("next start: %v", err) }); err != nil {
		t.Fatal(err)
	}
	crashes := presenterRecords(t, store, 1, func(r logwire.Record) bool {
		return r.Level == logwire.CrashLevel && r.Attrs["crash.kind"] == "fatal" && r.Attrs["crash.stack"] == output
	})
	if len(crashes) != 1 {
		t.Fatalf("%d crash records after the next start, want 1", len(crashes))
	}
	if crashes[0].Attrs["crash.value"] != presenterFatal {
		t.Errorf("crash value %q, want %q", crashes[0].Attrs["crash.value"], presenterFatal)
	}
	if want := logwire.FormatTimestamp(written); crashes[0].Time != want {
		t.Errorf("crash record time %s, want %s", crashes[0].Time, want)
	}
	if info, err := os.Stat(path); err != nil || info.Size() != 0 {
		t.Fatalf("crash-output after the report: %v, %v", info, err)
	}
}

// An empty or absent file reports nothing, and a crash is cut to crash@1's
// bounds on a character boundary.
func TestPresenterCrashReportsOnlyAWrittenFile(t *testing.T) {
	dir := t.TempDir()
	never := func(context.Context, logwire.Crash) error { t.Error("reported with no crash"); return nil }
	for range 2 {
		if err := reportPresenterCrashOutput(context.Background(), dir, crashName, never, func(err error) { t.Error(err) }); err != nil {
			t.Fatal(err)
		}
	}
	if info, err := os.Lstat(filepath.Join(dir, crashName)); err != nil || !info.Mode().IsRegular() || info.Size() != 0 {
		t.Fatalf("crash-output: %v %v", info, err)
	}
	long := presenterCrash("panic: "+strings.Repeat("é", crashStackBytes), "panic: "+strings.Repeat("é", crashValueBytes), time.Now())
	if len(long.Stack) > crashStackBytes || !strings.HasSuffix(long.Stack, "é") || len(long.Value) > crashValueBytes || !strings.HasSuffix(long.Value, "é") {
		t.Fatalf("cut crash: %d stack bytes, %d value bytes", len(long.Stack), len(long.Value))
	}
	if long.Kind != logwire.CrashKindFatal {
		t.Fatalf("kind %q", long.Kind)
	}
}

// linkTo puts a symbolic link, or on Windows without that privilege a
// junction for a folder, at link pointing to target.
func linkTo(t *testing.T, target, link string, folder bool) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		if runtime.GOOS != "windows" || !folder {
			t.Skipf("no symbolic link here: %v", err)
		}
		if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
			t.Skipf("no junction here: %v %s", err, out)
		}
	}
	t.Cleanup(func() { os.Remove(link) })
}

// A link or junction in the state folder's place, or in the crash-output
// file's place, is never followed: nothing behind it is read, reported,
// emptied or created.
func TestPresenterCrashOutputFollowsNoLink(t *testing.T) {
	never := func(context.Context, logwire.Crash) error { t.Error("reported through a link"); return nil }
	check := func(t *testing.T, dir, planted string) {
		t.Helper()
		if err := reportPresenterCrashOutput(context.Background(), dir, crashName, never, func(err error) { t.Error(err) }); !errors.Is(err, errPresenterCrashLink) {
			t.Errorf("report through a link: %v", err)
		}
		if err := capturePresenterCrashOutput(dir, crashName); !errors.Is(err, errPresenterCrashLink) {
			t.Errorf("capture through a link: %v", err)
		}
		if kept, err := os.ReadFile(planted); err != nil || string(kept) != presenterFatal {
			t.Errorf("the file behind the link: %v %q", err, kept)
		}
	}
	t.Run("folder", func(t *testing.T) {
		target := t.TempDir()
		planted := filepath.Join(target, crashName)
		if err := os.WriteFile(planted, []byte(presenterFatal), 0o600); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(t.TempDir(), "presenter")
		linkTo(t, target, link, true)
		check(t, link, planted)
		if entries, _ := os.ReadDir(target); len(entries) != 1 {
			t.Errorf("files made behind the link: %v", entries)
		}
	})
	t.Run("file", func(t *testing.T) {
		planted := filepath.Join(t.TempDir(), "elsewhere")
		if err := os.WriteFile(planted, []byte(presenterFatal), 0o600); err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		linkTo(t, planted, filepath.Join(dir, crashName), false)
		check(t, dir, planted)
	})
	// A hard link needs no privilege: the crash-output name is a second name
	// of a file elsewhere, which the presenter neither reads nor empties.
	t.Run("hardlink", func(t *testing.T) {
		planted := filepath.Join(t.TempDir(), "elsewhere")
		if err := os.WriteFile(planted, []byte(presenterFatal), 0o600); err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		if err := os.Link(planted, filepath.Join(dir, crashName)); err != nil {
			t.Skipf("no hard link here: %v", err)
		}
		check(t, dir, planted)
	})
}

// A file larger than crash@1's stack reports its newest bytes, from a
// character boundary: the latest crash is at the end.
func TestPresenterCrashReportsTheNewestOutput(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, crashName)
	newest := "goroutine 1 [running]:\nmain.latest()\n"
	output := strings.Repeat("é", crashStackBytes) + newest
	if err := os.WriteFile(path, []byte(output), 0o600); err != nil {
		t.Fatal(err)
	}
	var got logwire.Crash
	if err := reportPresenterCrashOutput(context.Background(), dir, crashName, func(_ context.Context, c logwire.Crash) error { got = c; return nil },
		func(err error) { t.Error(err) }); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(got.Stack, newest) || len(got.Stack) > crashStackBytes || !utf8.ValidString(got.Stack) || !strings.HasPrefix(got.Stack, "é") {
		t.Fatalf("reported %d stack bytes, valid %v, newest kept %v", len(got.Stack), utf8.ValidString(got.Stack), strings.HasSuffix(got.Stack, newest))
	}
	if info, err := os.Stat(path); err != nil || info.Size() != 0 {
		t.Fatalf("crash-output after the report: %v, %v", info, err)
	}
}

// A failed report leaves a file within four stacks for the next start and
// empties a larger one, naming the dropped bytes in the one WARN.
func TestPresenterCrashOutputGrowthIsBounded(t *testing.T) {
	refused := errors.New("crash@1 refused the report")
	for _, size := range []int{presenterCrashKeptBytes, presenterCrashKeptBytes + 1} {
		dir := t.TempDir()
		path := filepath.Join(dir, crashName)
		if err := os.WriteFile(path, []byte(strings.Repeat("x", size)), 0o600); err != nil {
			t.Fatal(err)
		}
		var warnings []error
		if err := reportPresenterCrashOutput(context.Background(), dir, crashName, func(context.Context, logwire.Crash) error { return refused },
			func(err error) { warnings = append(warnings, err) }); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(path)
		if err != nil || len(warnings) != 1 || !errors.Is(warnings[0], refused) {
			t.Fatalf("%d bytes: %v %v", size, warnings, err)
		}
		dropped := strings.Contains(warnings[0].Error(), fmt.Sprintf("%d bytes of crash output dropped", size))
		if size > presenterCrashKeptBytes && (info.Size() != 0 || !dropped) {
			t.Fatalf("%d bytes: kept %d, warning %q", size, info.Size(), warnings[0])
		}
		if size <= presenterCrashKeptBytes && (info.Size() != int64(size) || dropped) {
			t.Fatalf("%d bytes: kept %d, warning %q", size, info.Size(), warnings[0])
		}
	}
}

// presenterCrashContextPrecedes checks that the persisted context records of
// crash, those that carry its anchor, are the presenter's records from before
// its time, the test build's record among them.
func presenterCrashContextPrecedes(t *testing.T, sink *logstore.FileSink, crash logwire.Record) {
	t.Helper()
	if err := sink.Flush(); err != nil {
		t.Fatal(err)
	}
	at, err := time.Parse(time.RFC3339Nano, crash.Time)
	if err != nil {
		t.Fatal(err)
	}
	var anchor string
	var context []logwire.Record
	for cursor := ""; ; {
		scan, err := sink.ScanApplicationHistory(cursor)
		if err != nil || scan.Outcome != logwire.PageOutcomePage {
			t.Fatalf("scan: %v %v", scan.Outcome, err)
		}
		for _, row := range scan.Rows {
			r := row.Record
			if r.Level == logwire.CrashLevel && r.Time == crash.Time {
				anchor = r.Attrs[logstore.AttrContextAnchor]
			}
			if r.Attrs[logstore.AttrContext] != "" {
				context = append(context, r)
			}
		}
		if scan.AtEnd {
			break
		}
		cursor = scan.Next
	}
	found := false
	for _, r := range context {
		if r.Attrs[logstore.AttrContextAnchor] != anchor {
			continue
		}
		when, err := time.Parse(time.RFC3339Nano, r.Time)
		if err != nil || when.After(at) {
			t.Errorf("context record %q at %s follows the crash at %s", r.Msg, r.Time, crash.Time)
		}
		found = found || r.Msg == presenterBeforeCrash
	}
	if anchor == "" || !found {
		t.Errorf("the crash's persisted context (anchor %q) lacks %q: %v", anchor, presenterBeforeCrash, context)
	}
}

// Each presenter reports and empties only its own session's crash output
// file (ruling 2026-11-24 generated-only-2 6(d)).
func TestPresenterCrashReportsOnlyItsSession(t *testing.T) {
	dir := t.TempDir()
	for _, session := range []uint32{1, 2} {
		if err := os.WriteFile(filepath.Join(dir, presenterCrashOutputName(session)), []byte("panic: session "+strconv.Itoa(int(session))+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var reported []logwire.Crash
	if err := reportPresenterCrashOutput(context.Background(), dir, presenterCrashOutputName(1),
		func(_ context.Context, c logwire.Crash) error { reported = append(reported, c); return nil }, func(err error) { t.Error(err) }); err != nil {
		t.Fatal(err)
	}
	if len(reported) != 1 || reported[0].Value != "panic: session 1" {
		t.Fatalf("reported %v", reported)
	}
	if one, err := os.Stat(filepath.Join(dir, "crash-output-1")); err != nil || one.Size() != 0 {
		t.Fatalf("session 1's file after its report: %v %v", one, err)
	}
	if two, err := os.ReadFile(filepath.Join(dir, "crash-output-2")); err != nil || string(two) != "panic: session 2\n" {
		t.Fatalf("session 2's file: %v %q", err, two)
	}
}

// The value is the file's first panic or fatal error line, cut to crash@1's
// bound, or empty; the stack is its tail (ruling 6(c)).
func TestPresenterCrashValueIsTheFirstCrashLine(t *testing.T) {
	long := "panic: " + strings.Repeat("v", 3*crashValueBytes)
	for _, c := range []struct{ output, want string }{
		{"goroutine 1 [running]:\nmain.main()\n", ""},
		{"runtime: note\r\nfatal error: out of memory\r\npanic: later\n", "fatal error: out of memory"},
		{"x\n" + long + "\nmore\n", cutUTF8(long, crashValueBytes)},
		{"panic: no newline", "panic: no newline"},
	} {
		got, err := firstCrashLine(strings.NewReader(c.output))
		if err != nil || got != c.want {
			t.Errorf("first crash line of %.40q: %.60q %v, want %.60q", c.output, got, err, c.want)
		}
	}
}
