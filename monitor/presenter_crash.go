package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"time"
	"unicode/utf8"

	facade "github.com/openabstractions/abstraction-facade/go"
	logwire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
)

// The Asks presenter's own crash output (architect ruling 2026-11-24
// generated-only, ruling 5). The supervisor starts the presenter through the
// desktop shell, a launch that passes no handle, so the presenter keeps its
// Go fatal output itself: in the file crash-output-<session> in its own state
// folder, one per session as the presenter is (ruling 2026-11-24
// generated-only-2 6(d)). At its next start, which the supervisor makes
// within its check interval, the presenter reports its session's non-empty
// file through abstraction.logging/crash@1 Report as a crash of kind fatal at
// the file's modification time, under its own proven identity, and then
// empties it (ruling 6(c)). A failed report leaves the file for the start
// after.

// presenterCrashOutputName is the crash output file of session's presenter
// in the presenter's state folder, beside question-<session>.
func presenterCrashOutputName(session uint32) string {
	return fmt.Sprintf("crash-output-%d", session)
}

// presenterCrashReportBudget bounds the start's resolution of crash@1 and
// its Report together; it runs only when a crash waits.
const presenterCrashReportBudget = 5 * time.Second

// presenterCrashWarning is the message of the WARN record a failed report
// writes.
const presenterCrashWarning = "presenter crash not reported"

// startPresenterCrashOutput reports and empties the crash output file name
// an earlier run of this session's presenter left in dir, then sends this
// process's fatal output to that file. A report that fails leaves the file
// and calls warn once. It answers why the file could not be used, and the
// presenter then runs with its fatal output on standard error only.
func startPresenterCrashOutput(ctx context.Context, dir, name string, report func(context.Context, logwire.Crash) error, warn func(error)) error {
	if err := reportPresenterCrashOutput(ctx, dir, name, report, warn); err != nil {
		return err
	}
	return capturePresenterCrashOutput(dir, name)
}

// reportPresenterCrashOutput reports the non-empty crash output file name in
// dir as one crash of kind fatal at the file's modification time, then
// empties it.
func reportPresenterCrashOutput(ctx context.Context, dir, name string, report func(context.Context, logwire.Crash) error, warn func(error)) error {
	f, err := openPresenterCrashFile(dir, name, os.O_RDWR)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	size := info.Size()
	if size == 0 {
		return nil
	}
	first, err := firstCrashLine(f)
	if err != nil {
		return err
	}
	// The newest output is the latest crash: a larger file is read from its
	// last crashStackBytes, starting at a character.
	if _, err := f.Seek(max(0, size-crashStackBytes), io.SeekStart); err != nil {
		return err
	}
	tail, err := io.ReadAll(io.LimitReader(f, crashStackBytes))
	if err != nil {
		return err
	}
	if size > crashStackBytes {
		for len(tail) > 0 && !utf8.RuneStart(tail[0]) {
			tail = tail[1:]
		}
	}
	crash := presenterCrash(string(tail), first, info.ModTime())
	bounded, cancel := context.WithTimeout(ctx, presenterCrashReportBudget)
	defer cancel()
	if err := report(bounded, crash); err != nil {
		// The file waits for the next start, up to a bound: a file past it
		// is emptied, and the one WARN names what was dropped.
		if size > presenterCrashKeptBytes {
			if terr := f.Truncate(0); terr != nil {
				warn(errors.Join(err, terr))
				return nil
			}
			warn(fmt.Errorf("%w; %d bytes of crash output dropped", err, size))
			return nil
		}
		warn(err)
		return nil
	}
	return f.Truncate(0)
}

// presenterCrashKeptBytes is the most crash output a failed report leaves
// for the next start: four of crash@1's stacks.
const presenterCrashKeptBytes = 4 * crashStackBytes

// crashStackBytes is the longest stack crash@1 admits (logging.thrift Crash).
const crashStackBytes = 262144

// crashValueBytes is the longest value crash@1 admits.
const crashValueBytes = 16384

// presenterCrash is Go's fatal output as crash@1 carries it (ruling
// 2026-11-24 generated-only-2 6(c)): kind fatal, the output's tail as the
// stack, the file's first panic or fatal error line as the value, empty when
// it has none, and the time the file was last written as the crash's time.
// Go writes a fatal error's own line to standard error only. Each text is cut
// on a character boundary.
func presenterCrash(output, first string, written time.Time) logwire.Crash {
	return logwire.Crash{Kind: logwire.CrashKindFatal, Stack: cutUTF8(output, crashStackBytes), Value: cutUTF8(first, crashValueBytes),
		Program: panelProgram, Time: logwire.FormatTimestamp(written)}
}

// firstCrashLine is the first line of r that starts with "panic: " or
// "fatal error: ", cut to crashValueBytes on a character boundary, or empty.
// It holds at most one cut line in memory.
func firstCrashLine(r io.Reader) (string, error) {
	lines := bufio.NewReaderSize(r, 4096)
	for {
		var line []byte
		for {
			chunk, err := lines.ReadSlice('\n')
			if len(line) <= crashValueBytes {
				line = append(line, chunk[:min(len(chunk), crashValueBytes+1-len(line))]...)
			}
			if errors.Is(err, bufio.ErrBufferFull) {
				continue
			}
			text := strings.TrimRight(string(line), "\r\n")
			if strings.HasPrefix(text, "panic: ") || strings.HasPrefix(text, "fatal error: ") {
				return cutUTF8(text, crashValueBytes), nil
			}
			if errors.Is(err, io.EOF) {
				return "", nil
			}
			if err != nil {
				return "", err
			}
			break
		}
	}
}

// cutUTF8 cuts s to at most n bytes on a character boundary.
func cutUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// capturePresenterCrashOutput opens the crash output file name in dir for
// appending and makes it this process's crash output. The runtime keeps its
// own duplicate of the handle.
func capturePresenterCrashOutput(dir, name string) error {
	f, err := openPresenterCrashFile(dir, name, os.O_WRONLY|os.O_APPEND)
	if err != nil {
		return err
	}
	defer f.Close()
	return debug.SetCrashOutput(f, debug.CrashOptions{})
}

// errPresenterCrashLink refuses a crash output file or folder that is a link,
// a junction or anything but a plain file or folder.
var errPresenterCrashLink = errors.New("presenter crash output: not a plain file in a plain folder")

// openPresenterCrashFile opens the crash output file in dir with flag,
// creating the file when it is absent. It follows no link or junction: the
// folder and the file must each be plain, and the file opened must be the one
// at that name after the open as well.
func openPresenterCrashFile(dir, name string, flag int) (*os.File, error) {
	if folder, err := os.Lstat(dir); err != nil {
		return nil, err
	} else if !folder.IsDir() || folder.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
		return nil, errPresenterCrashLink
	}
	path := filepath.Join(dir, name)
	before, err := os.Lstat(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		// Created here, never through a name that already exists.
		flag |= os.O_CREATE | os.O_EXCL
	case err != nil:
		return nil, err
	case !before.Mode().IsRegular():
		return nil, errPresenterCrashLink
	}
	f, err := os.OpenFile(path, flag, 0o600)
	if err != nil {
		return nil, err
	}
	opened, err := f.Stat()
	if err == nil {
		var after os.FileInfo
		if after, err = os.Lstat(path); err == nil && (!after.Mode().IsRegular() || !opened.Mode().IsRegular() || !os.SameFile(opened, after)) {
			err = errPresenterCrashLink
		}
	}
	if err == nil {
		// A second name (a hard link) would let another path write or read
		// the file the presenter reports and empties.
		var links int
		if links, err = presenterCrashLinks(f); err == nil && links != 1 {
			err = errPresenterCrashLink
		}
	}
	if err != nil {
		//unchecked: the refused file is closed unused
		f.Close()
		return nil, err
	}
	return f, nil
}

// warnPresenterCrashNotReported writes the one WARN record of a failed
// report. The crash stays in the file for the next start.
func warnPresenterCrashNotReported(ctx context.Context, sink *panelLog, err error) {
	bounded, cancel := context.WithTimeout(ctx, presenterCrashReportBudget)
	defer cancel()
	if werr := sink.record(bounded, slog.LevelWarn, presenterCrashWarning, map[string]string{"error": err.Error()}); werr != nil {
		//unchecked: a failed write to stderr has no fallback destination
		fmt.Fprintf(os.Stderr, "%s: %v (log: %v)\n", presenterCrashWarning, err, werr)
	}
}

// reportPresenterCrash reports crash through the runtime's crash@1 service.
// The service stamps the presenter's proven identity on the record.
func reportPresenterCrash(ctx context.Context, crash logwire.Crash) error {
	binding, err := panelMachine().ResolveService(ctx, "abstraction.logging/crash@1", facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		return err
	}
	outcome, err := logwire.NewCrashReporterClient(binding.Transport().WithContext(ctx)).Report(crash)
	if err != nil {
		return err
	}
	if outcome != logwire.CrashOutcomeRecorded {
		return fmt.Errorf("crash report %s", outcome)
	}
	return nil
}
