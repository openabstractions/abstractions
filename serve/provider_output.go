package main

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	logstore "github.com/openabstractions/abstraction-logging/go/service/store"

	"github.com/openabstractions/abstraction-facade/go-core/redact"
)

// A launched provider's standard output and error come through two pipes
// the runtime creates, and each line becomes a record of the provider's own
// program in the logging service (designs/0.9.0/logging.md 3.1, ruling A9 of
// 2026-11-22): the emitter comes from the launch, the declaration's program,
// and never from the line. stdout lines are INFO and stderr lines WARN, so a
// provider that exits before it answers leaves its reason in persisted
// history. The service redacts each record before its ring (LOG-S19) and
// applies the provider's tiers and budgets. No file is written.
const (
	// providerLineLimit cuts one line; the service cuts records again.
	providerLineLimit = 4 << 10
	// providerTailLimit bounds the last line an exit reason carries.
	providerTailLimit = 240
	// providerTailWait bounds how long an exit waits for the reader.
	providerTailWait = 500 * time.Millisecond
	// providerCrashDir holds the providers' private crash output files
	// beside the declarations folder.
	providerCrashDir = "provider-crash"
)

// The attribute keys a captured output line carries: the stream, the
// launched program, the launch and its process id. The adopters' launchers
// use the same keys.
const (
	attrOutputStream  = "output.stream"
	attrOutputProgram = "output.program"
	attrOutputLaunch  = "output.launch"
	attrOutputPID     = "output.pid"
)

// providerLaunch names one launch of a provider: its declaration, its
// program, the emitter its lines carry, made from that program when the
// launch starts, a fresh launch id and, once started, its process.
type providerLaunch struct {
	name    string
	program string
	id      string
	pid     atomic.Int64
	emitter logstore.Emitter
	// emitterErr is why the program has no emitter; its lines are dropped.
	emitterErr error
	// reported is set once this launch reported a lost line.
	reported atomic.Bool
}

// providerOutputLine admits one captured line of a launch.
type providerOutputLine func(launch *providerLaunch, stream, line string)

// newProviderLaunch names a launch of program from declaration name. The
// emitter comes from the program as this launch starts it (ruling A9), so a
// program updated in place carries its new identity from its next launch.
func newProviderLaunch(name, program string) *providerLaunch {
	var id [8]byte
	//unchecked: crypto/rand.Read never fails on supported platforms (Go 1.24)
	rand.Read(id[:])
	launch := &providerLaunch{name: name, program: program, id: hex.EncodeToString(id[:])}
	launch.emitter, launch.emitterErr = programLogEmitter(program)
	return launch
}

// lost reports, once per launch, a line that could not be admitted.
func (l *providerLaunch) lost(report func(error), err error) {
	if report != nil && !l.reported.Swap(true) {
		report(fmt.Errorf("provider %s output launch %s: %w", l.name, l.id, err))
	}
}

// providerOutputRecorder admits each captured line as a record of the
// launched provider's program, under this runtime's account. A store that
// takes no attributed writes keeps no output.
func providerOutputRecorder(sink logstore.Sink, report func(error)) providerOutputLine {
	store, ok := sink.(interface {
		AdmitAttributed(logstore.Record, logstore.Emitter) error
	})
	if !ok {
		return nil
	}
	return func(launch *providerLaunch, stream, line string) {
		if launch.emitterErr != nil {
			launch.lost(report, launch.emitterErr)
			return
		}
		level := logstore.LevelInfo
		if stream == "stderr" {
			level = logstore.LevelWarn
		}
		attrs := map[string]string{attrOutputStream: stream, attrOutputProgram: launch.program, attrOutputLaunch: launch.id}
		if pid := launch.pid.Load(); pid > 0 {
			attrs[attrOutputPID] = strconv.FormatInt(pid, 10)
		}
		record := logstore.Record{Schema: 1, Time: logstore.At(time.Now()), Level: level, Msg: line, Attrs: attrs}
		if err := store.AdmitAttributed(record, launch.emitter); err != nil {
			launch.lost(report, err)
		}
	}
}

// useOutputRecords sets where a provider's captured output is admitted.
func (p *runtimeProviders) useOutputRecords(record providerOutputLine) {
	p.mu.Lock()
	p.outputRecord = record
	p.mu.Unlock()
}

// providerOutput reads one launched child's standard output and error and
// keeps the last non-empty line.
type providerOutput struct {
	launch *providerLaunch
	// stdout and stderr are the ends the child writes; the runtime closes
	// its own copies once the child has started.
	stdout, stderr *os.File

	mu      sync.Mutex
	last    string
	done    chan struct{}
	readers sync.WaitGroup
}

// openProviderOutput makes the two pipes a child's output goes through and
// starts reading them into record, which may be nil: the lines are then
// dropped and the last line is still kept.
func openProviderOutput(launch *providerLaunch, record providerOutputLine) (*providerOutput, error) {
	o := &providerOutput{launch: launch, done: make(chan struct{})}
	outRead, outWrite, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	errRead, errWrite, err := os.Pipe()
	if err != nil {
		//unchecked: the second pipe failed; the first is closed unread
		outRead.Close()
		//unchecked: as above
		outWrite.Close()
		return nil, err
	}
	o.stdout, o.stderr = outWrite, errWrite
	o.readers.Add(2)
	go o.drain(outRead, "stdout", record)
	go o.drain(errRead, "stderr", record)
	go func() {
		o.readers.Wait()
		close(o.done)
	}()
	return o, nil
}

// started closes the runtime's copies of the write ends, so the readers end
// when the child and every process it handed the pipes to have exited.
func (o *providerOutput) started() {
	//unchecked: the child holds its own copy of the pipe; closing ours only lets the reader see the end
	o.stdout.Close()
	//unchecked: as above
	o.stderr.Close()
}

// safeTail is a provider's output line as an exit reason may carry it: one
// line made safe by redact.Line, the owner of the rules for showing provider
// and engine text, cut to providerTailLimit bytes on a character boundary.
// The whole line is in the provider's records.
func safeTail(line string) string {
	return redact.Line(line, providerTailLimit)
}

// settle waits until the readers have recorded the child's last line, or
// providerTailWait at most: a process the child started can hold the pipes
// open after the child itself exited.
func (o *providerOutput) settle() {
	timer := time.NewTimer(providerTailWait)
	defer timer.Stop()
	select {
	case <-o.done:
	case <-timer.C:
	}
}

// tail is the last non-empty line the child wrote, made safe, once the
// output has settled.
func (o *providerOutput) tail() string {
	o.settle()
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.last
}

// drain reads one stream to its end. A line past providerLineLimit is cut
// there and its rest, up to the next newline, dropped: the reader never
// stops on a long line, and a credential straddling the cut never becomes a
// record of its own the service cannot recognise.
func (o *providerOutput) drain(read *os.File, stream string, record providerOutputLine) {
	defer o.readers.Done()
	defer read.Close()
	reader := bufio.NewReaderSize(read, providerLineLimit)
	var pending []byte
	skipping := false
	emit := func() {
		line := strings.TrimRight(string(pending), "\r\n")
		pending = pending[:0]
		if len(line) > providerLineLimit {
			line = line[:providerLineLimit]
		}
		if record != nil && strings.TrimSpace(line) != "" {
			record(o.launch, stream, line)
		}
		if safe := safeTail(line); safe != "" {
			o.mu.Lock()
			o.last = safe
			o.mu.Unlock()
		}
	}
	for {
		chunk, err := reader.ReadSlice('\n')
		if skipping {
			if err == nil {
				skipping = false
			} else if !errors.Is(err, bufio.ErrBufferFull) {
				return
			}
			continue
		}
		pending = append(pending, chunk...)
		switch {
		case err == nil:
			emit()
		case errors.Is(err, bufio.ErrBufferFull):
			emit()
			skipping = true
		default:
			if len(pending) > 0 {
				emit()
			}
			return
		}
	}
}

// legacyProviderLogs is the folder where launched providers' output files
// were kept before the output became records.
const legacyProviderLogs = "provider-logs"

// removeLegacyLogs removes the output files and crash files earlier
// runtimes kept beside the declarations folder, then the folder once empty,
// and the crash files they named by path in the crash folder. Only regular
// files with those names go; anything else stays.
func (p *runtimeProviders) removeLegacyLogs() {
	if p.dir == "" {
		return
	}
	// Crash output files an earlier runtime named by path are removed
	// unread; this runtime's crash files have no name another process opens.
	if crash := providerCrashFolder(p.dir); plainFolder(crash) {
		named, _ := filepath.Glob(filepath.Join(crash, "*.crash"))
		for _, path := range named {
			if info, err := os.Lstat(path); err == nil && info.Mode().IsRegular() {
				//unchecked: a file that stays is read by no launch
				_ = os.Remove(path)
			}
		}
	}
	dir := filepath.Join(filepath.Dir(p.dir), legacyProviderLogs)
	// A link or junction in the folder's place is never followed.
	if !plainFolder(dir) {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		if !entry.Type().IsRegular() || !(strings.HasSuffix(name, ".log") || strings.HasSuffix(name, ".log.1") || strings.HasSuffix(name, ".crash")) {
			continue
		}
		if err := os.Remove(filepath.Join(dir, name)); err != nil && p.report != nil {
			p.report(fmt.Errorf("earlier provider output %s: %w", name, err))
		}
	}
	//unchecked: a folder that still holds anything else stays
	_ = os.Remove(dir)
}

// plainFolder reports whether path is a folder itself: no symbolic link,
// junction or other reparse point.
func plainFolder(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.IsDir() && info.Mode()&(os.ModeSymlink|os.ModeIrregular) == 0
}

// providerCrashFolder holds the providers' private crash output files in the
// runtime state whose declarations live in providersDir, or "" with no state.
func providerCrashFolder(providersDir string) string {
	if providersDir == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(providersDir), providerCrashDir)
}
