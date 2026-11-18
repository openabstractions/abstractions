package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	logservice "github.com/openabstractions/abstraction-logging/go/service"
	"io"
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/openabstractions/abstraction-facade/go-core/handles"

	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
)

// Crash capture of the runtime itself (logging LOG-S18, designs/0.9.0/logging.md
// 3.6 and L5).
//
//   - A generated dispatcher that recovers a handler panic writes it to
//     standard error and to slog's default handler. The runtime's handler
//     writes that panic to the runtime's own log as one ERROR record with
//     the crash attributes, and every other slog record as one host log line,
//     as slog's own handler did.
//   - A fatal runtime error or an unrecovered panic on any goroutine ends the
//     process. Its Go crash output goes to the private file the supervisor
//     passed as an inherited handle (--crash-output <handle>); after the exit
//     the supervisor reads it and passes its report to the next run on
//     another inherited handle (--crash-report <handle>), which writes it to
//     the runtime's log at ERROR+4 once its store is open.

// runtimeCrashLog is the runtime's slog handler.
type runtimeCrashLog struct {
	out   logstore.Sink
	host  io.Writer
	attrs []slog.Attr
	group string
}

// useRuntimeCrashLog installs the runtime's slog handler. The standard log
// package keeps writing host log lines directly, as before.
func useRuntimeCrashLog(out logstore.Sink, host io.Writer) {
	if out == nil {
		return
	}
	writer, flags := log.Writer(), log.Flags()
	slog.SetDefault(slog.New(&runtimeCrashLog{out: out, host: host}))
	// slog.SetDefault routes the log package through the new handler; the
	// runtime's log.Printf lines stay plain host log lines.
	log.SetOutput(writer)
	log.SetFlags(flags)
}

func (h *runtimeCrashLog) Enabled(_ context.Context, level slog.Level) bool {
	return level >= slog.LevelInfo
}

func (h *runtimeCrashLog) Handle(_ context.Context, r slog.Record) error {
	attrs := map[string]string{}
	var text strings.Builder
	text.WriteString(r.Level.String() + " " + r.Message)
	add := func(a slog.Attr) bool {
		key := a.Key
		if h.group != "" {
			key = h.group + "." + key
		}
		attrs[key] = a.Value.Resolve().String()
		if !strings.HasPrefix(key, "crash.") {
			value := a.Value.Resolve().String()
			if value == "" || strings.ContainsAny(value, " =\"\t\r\n") {
				value = strconv.Quote(value)
			}
			fmt.Fprintf(&text, " %s=%s", key, value)
		}
		return true
	}
	for _, a := range h.attrs {
		add(a)
	}
	r.Attrs(add)
	if attrs["crash.kind"] == "" {
		// An slog record is a record of the runtime at its own level while
		// the store is open (runtime_diagnostics.go), and a host log line
		// otherwise.
		runtimeRecordTo(h.host, logstore.Record{Schema: 1, Time: logstore.At(r.Time), Level: logstore.Level(r.Level), Msg: r.Message, Attrs: attrs}, text.String())
		return nil
	}
	// A recovered panic: the process lives on, so the record is an ERROR
	// rather than a crash of the process (LOG-S18).
	record := logservice.ObservedCrash{Kind: attrs["crash.kind"], Value: attrs["crash.value"], Stack: attrs["crash.stack"],
		Source: attrs["crash.source"], Service: attrs["crash.service"], Method: attrs["crash.method"], At: r.Time}.Record()
	record.Level = logstore.LevelError
	record.Msg = r.Message
	return h.out.Write(record)
}

func (h *runtimeCrashLog) WithAttrs(attrs []slog.Attr) slog.Handler {
	c := *h
	c.attrs = append(append([]slog.Attr(nil), h.attrs...), attrs...)
	return &c
}

func (h *runtimeCrashLog) WithGroup(name string) slog.Handler {
	c := *h
	if c.group != "" {
		name = c.group + "." + name
	}
	c.group = name
	return &c
}

// runtimeCrashReport is the supervisor's report of a run that ended with Go
// crash output.
type runtimeCrashReport struct {
	PID      int       `json:"pid"`
	ExitCode int64     `json:"exit_code"`
	HasExit  bool      `json:"has_exit"`
	Ended    time.Time `json:"ended"`
	Output   string    `json:"output"`
}

// maxRuntimeCrashReport bounds a report the runtime reads. JSON writes one
// byte of crash output as at most six.
const maxRuntimeCrashReport = 6*crashOutputBytes + 4096

// readRuntimeCrashReport reads the previous run's crash report from the
// inherited handle whose decimal value is handle, and closes the handle. An
// empty value reads nothing; a path is refused.
func readRuntimeCrashReport(handle string) (*runtimeCrashReport, error) {
	if handle == "" {
		return nil, nil
	}
	value, err := strconv.ParseUint(handle, 10, 31)
	if err != nil {
		return nil, errors.New("crash report: the report is an inherited handle's value")
	}
	b, err := handles.Ops{}.ReadDocument(int64(value), maxRuntimeCrashReport)
	if err != nil {
		return nil, fmt.Errorf("crash report: %w", err)
	}
	var r runtimeCrashReport
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, fmt.Errorf("crash report: %w", err)
	}
	return &r, nil
}

// deliverRuntimeCrashReport writes the previous run's crash to the runtime's
// own log at ERROR+4. Its text is inert (LOG-R9).
func deliverRuntimeCrashReport(out logstore.Sink, r *runtimeCrashReport, report func(error)) {
	if r == nil {
		return
	}
	if out == nil {
		report(errors.New("crash report: the runtime has no log to write it to"))
		return
	}
	kind, value := crashKind(r.Output)
	record := logservice.ObservedCrash{Kind: kind, Value: value, Stack: r.Output, Source: "supervisor",
		ExitCode: r.ExitCode, HasExit: r.HasExit, PID: r.PID, At: r.Ended}.Record()
	if err := out.Write(record); err != nil {
		report(fmt.Errorf("crash report: %w", err))
	}
}

// runtimeCrashFiles is the supervisor's side (rulings 2026-11-23, 6). Each
// launch gets a fresh private crash output file as an inherited handle, and
// the supervisor reads it through its own handle after the child ends. A
// crashed run's report stays in the supervisor's memory and reaches each
// following launch as a private file on an inherited handle, until a launch
// reads ready. The command line carries handle values and never a path.
type runtimeCrashFiles struct {
	mu      sync.Mutex
	dir     string
	output  *os.File
	pending []byte
	logf    func(string, ...any)
	now     func() time.Time
}

func newRuntimeCrashFiles(dir string, logf func(string, ...any)) *runtimeCrashFiles {
	if dir == "" {
		return nil
	}
	if logf == nil {
		logf = func(string, ...any) {}
	}
	c := &runtimeCrashFiles{dir: dir, logf: logf, now: time.Now}
	removeEarlierRuntimeCrashFiles(dir, logf)
	return c
}

// removeEarlierRuntimeCrashFiles removes, unread, the crash output and
// report files a supervisor of the path form left in dir. This version
// writes no such file, so any one found there may have been planted by
// another process; reading it would report a crash no supervisor observed.
// A link or junction in the folder's place is never followed.
func removeEarlierRuntimeCrashFiles(dir string, logf func(string, ...any)) {
	if !plainFolder(dir) {
		return
	}
	outputs, _ := filepath.Glob(filepath.Join(dir, "runtime-*.out"))
	reports, _ := filepath.Glob(filepath.Join(dir, "runtime-*.report"))
	for _, path := range append(outputs, reports...) {
		if err := os.Remove(path); err != nil {
			logf("runtime crash file of an earlier supervisor not removed: %v", err)
		} else {
			logf("removed %s, an earlier supervisor's crash file, unread", filepath.Base(path))
		}
	}
}

// launch prepares the next launch's crash handles: args name their values to
// the child, and l carries them into the launch. The caller closes l
// once the launch returned. A file that cannot be made leaves its
// handle out with a log line, and the child runs without it.
func (c *runtimeCrashFiles) launch() (args []string, l *crashLaunch) {
	l = &crashLaunch{}
	if c == nil {
		return nil, l
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.output != nil {
		//unchecked: an output no collect read belongs to no child now
		c.output.Close()
		c.output = nil
	}
	// A link or junction in the folder's place is never followed: the
	// launch then gets no crash files and the report waits in memory.
	if err := os.MkdirAll(c.dir, 0o700); err != nil {
		c.logf("runtime crash folder: %v; this launch keeps no crash output", err)
		return nil, l
	}
	if !plainFolder(c.dir) {
		c.logf("runtime crash folder %s is not a plain folder; this launch keeps no crash output", c.dir)
		return nil, l
	}
	output, err := privateCrashFile(c.dir, "output")
	if err == nil {
		var value string
		if value, err = l.pass(output, false); err == nil {
			c.output = output
			args = append(args, "--crash-output", value)
		} else {
			output.Close()
		}
	}
	if err != nil {
		c.logf("runtime crash output not passed: %v", err)
	}
	if c.pending != nil {
		value, err := c.passReport(l)
		if err != nil {
			c.logf("runtime crash report not passed: %v", err)
		} else {
			args = append(args, "--crash-report", value)
		}
	}
	return args, l
}

// passReport writes the pending report to a fresh private file and passes
// it read-only.
func (c *runtimeCrashFiles) passReport(l *crashLaunch) (string, error) {
	f, err := privateCrashFile(c.dir, "report")
	if err != nil {
		return "", err
	}
	value := ""
	if _, err = f.Write(c.pending); err == nil {
		if _, err = f.Seek(0, io.SeekStart); err == nil {
			value, err = l.pass(f, true)
		}
	}
	if err != nil {
		f.Close()
		return "", err
	}
	l.owned = append(l.owned, f)
	return value, nil
}

// started records a launch that read ready: the runtime writes the report
// to its log before it reads ready, so no later launch gets it.
func (c *runtimeCrashFiles) started() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.pending = nil
	c.mu.Unlock()
}

// dismiss closes the crash output of a child that asked to start again (exit
// 7): it ended in order and makes no report. A report that waits for a launch
// that reads ready still waits.
func (c *runtimeCrashFiles) dismiss() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.output != nil {
		//unchecked: closing the last handle deletes the private file
		c.output.Close()
		c.output = nil
	}
}

// collect reads the ended child's crash output. Output means a Go fatal error
// or an unrecovered panic; the report then waits for the next launch.
func (c *runtimeCrashFiles) collect(pid int, exit error) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	output, crashed := readCrashOutput(c.output)
	if c.output != nil {
		//unchecked: closing the last handle deletes the private file
		c.output.Close()
		c.output = nil
	}
	if !crashed {
		return
	}
	r := runtimeCrashReport{PID: pid, Ended: c.now().UTC(), Output: output}
	var coded interface{ ExitCode() int }
	if errors.As(exit, &coded) {
		r.ExitCode, r.HasExit = int64(coded.ExitCode()), true
	}
	if b, err := json.Marshal(r); err == nil {
		c.pending = b
	}
}

// providerCrashOutput makes one provider launch's private crash output file
// in the providers' crash folder and passes it on l. It answers the file,
// which the supervisor reads after the exit and closes, and the value the
// child names it by; no file when the runtime keeps no state. A link or
// junction in the folder's place is never followed: the launch then keeps
// no crash output.
func (p *runtimeProviders) providerCrashOutput(l *crashLaunch) (*os.File, string, error) {
	folder := providerCrashFolder(p.dir)
	if folder == "" {
		return nil, "", nil
	}
	if err := os.MkdirAll(folder, 0o700); err != nil {
		return nil, "", err
	}
	if !plainFolder(folder) {
		return nil, "", fmt.Errorf("crash folder %s is not a plain folder", folder)
	}
	f, err := privateCrashFile(folder, "crash")
	if err != nil {
		return nil, "", err
	}
	value, err := l.pass(f, false)
	if err != nil {
		f.Close()
		return nil, "", err
	}
	return f, value, nil
}

// useCrashRecords sets where a provider's crash is written.
func (p *runtimeProviders) useCrashRecords(record func(string, logservice.ObservedCrash)) {
	p.mu.Lock()
	p.crashRecord = record
	p.mu.Unlock()
}

// providerCrashed reads an ended provider's crash output. Output means a Go
// fatal error or an unrecovered panic; the crash is written under the
// provider's program at ERROR+4, where the store also persists the
// provider's records from before it (LOG-S16).
func (p *runtimeProviders) providerCrashed(program string, output *os.File, pid, code int) {
	text, crashed := readCrashOutput(output)
	if !crashed {
		return
	}
	p.mu.Lock()
	record := p.crashRecord
	p.mu.Unlock()
	if record == nil {
		return
	}
	kind, value := crashKind(text)
	record(program, logservice.ObservedCrash{Kind: kind, Value: value, Stack: text, Source: "supervisor",
		ExitCode: int64(code), HasExit: true, PID: pid})
}

// providerCrashRecorder writes a provider's crash under the provider's own
// program, which the runtime launched from its declaration (ruling A9: the
// stamp comes from the launch, never from the content).
func providerCrashRecorder(sink logstore.Sink, report func(error)) func(string, logservice.ObservedCrash) {
	store, ok := sink.(interface {
		AdmitAttributed(logstore.Record, logstore.Emitter) error
	})
	if !ok {
		return nil
	}
	return func(program string, crash logservice.ObservedCrash) {
		emitter, err := programLogEmitter(program)
		if err == nil {
			err = store.AdmitAttributed(crash.Record(), emitter)
		}
		if err != nil {
			report(fmt.Errorf("provider crash record: %w", err))
		}
	}
}

// crashOutputBytes bounds what the supervisor reads of one crash output. Go
// writes the panic value and the crashing goroutine first.
const crashOutputBytes = 256 << 10

// readCrashOutput reads a private crash output file from its start through
// the supervisor's own handle. It returns the head of the text, at most
// crashOutputBytes, and false when the child wrote nothing, which is every
// exit without a Go fatal error.
func readCrashOutput(f *os.File) (string, bool) {
	if f == nil {
		return "", false
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return "", false
	}
	b, err := io.ReadAll(io.LimitReader(f, crashOutputBytes))
	if err != nil || len(strings.TrimSpace(string(b))) == 0 {
		return "", false
	}
	return string(b), true
}

// crashKind classifies Go's fatal output: "panic" for an unrecovered panic
// and "fatal" for a fatal runtime error or anything else. value is its first
// line.
func crashKind(output string) (kind, value string) {
	first, _, _ := strings.Cut(strings.TrimLeft(output, "\r\n"), "\n")
	first = strings.TrimRight(first, "\r")
	if strings.HasPrefix(first, "panic: ") {
		return "panic", strings.TrimPrefix(first, "panic: ")
	}
	return "fatal", strings.TrimPrefix(first, "fatal error: ")
}
