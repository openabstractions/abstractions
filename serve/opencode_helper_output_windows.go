package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/openabstractions/abstraction-facade/go/client"

	"github.com/openabstractions/abstraction-storage/go/layout"
)

// A chat helper's standard error becomes OA logging records of this launcher,
// one per line (logging ruling C1 of 2026-11-23, A9 of 2026-11-22). The
// launcher is a client of the runtime and attests only itself: each record
// names the helper program, its process and the stream, which the launch
// knows; the line's content names nothing. The service redacts each record
// on admission (LOG-S19). No file keeps the lines. Without the logging
// service the lines are dropped and the helpers run as before.

// removeLegacyOpenCodeHelperLog removes the file, and its one earlier
// generation, where earlier launchers and plugins appended the helpers'
// standard error unredacted. Only regular files in a plain folder go: a
// link or junction is never followed.
func removeLegacyOpenCodeHelperLog() {
	roaming, err := layout.AccountRoamingAppData()
	if err != nil {
		return
	}
	folder := filepath.Join(roaming, "OpenAbstractions", "mcp-gateway")
	if info, err := os.Lstat(folder); err != nil || !info.IsDir() || info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
		return
	}
	for _, name := range []string{"opencode-helpers.log", "opencode-helpers.log.1"} {
		path := filepath.Join(folder, name)
		if info, err := os.Lstat(path); err == nil && info.Mode().IsRegular() {
			//unchecked: a file that stays is removed by the next launch
			_ = os.Remove(path)
		}
	}
}

const (
	// openCodeHelperLineLimit cuts a line without an end.
	openCodeHelperLineLimit = 16 << 10
	// openCodeHelperQueue bounds the lines waiting for OA logging.
	openCodeHelperQueue = 256
	// openCodeHelperRetry is how long lines are dropped after OA logging
	// failed.
	openCodeHelperRetry = 30 * time.Second
)

type openCodeHelperLine struct {
	text  string
	attrs map[string]string
}

// openCodeHelperOutput writes the helpers' lines through this launcher's
// logging client without holding up a helper: a line that finds the queue
// full, or arrives while logging is unavailable, is dropped.
type openCodeHelperOutput struct {
	lines chan openCodeHelperLine
}

func newOpenCodeHelperOutput(ctx context.Context, machine *client.Machine) *openCodeHelperOutput {
	o := &openCodeHelperOutput{lines: make(chan openCodeHelperLine, openCodeHelperQueue)}
	if machine == nil {
		return o
	}
	go func() {
		var sink *client.SinkClient
		var retryAt time.Time
		for {
			var line openCodeHelperLine
			select {
			case <-ctx.Done():
				return
			case line = <-o.lines:
			}
			if time.Now().Before(retryAt) {
				continue
			}
			call, cancel := context.WithTimeout(ctx, 5*time.Second)
			var err error
			if sink == nil {
				bound, resolveErr := machine.ResolveLoggingSink(call, client.Requirements{Scope: client.ScopeLocal})
				if err = resolveErr; err == nil {
					sink = bound
				}
			}
			if err == nil {
				err = sink.WithContext(call).Write(logRecord(int64(logstore.LevelInfo), line.text, line.attrs))
			}
			cancel()
			if err != nil {
				sink, retryAt = nil, time.Now().Add(openCodeHelperRetry)
			}
		}
	}()
	return o
}

// read queues each line of a helper's stream until it ends.
func (o *openCodeHelperOutput) read(r io.Reader, program string, pid int, stream string) {
	attrs := map[string]string{"output.program": program, "output.pid": strconv.Itoa(pid), "output.stream": stream}
	reader := bufio.NewReaderSize(r, openCodeHelperLineLimit)
	var pending []byte
	flush := func() {
		text := strings.TrimRightFunc(strings.ToValidUTF8(string(bytes.TrimRight(pending, "\r\n")), "�"), unicode.IsSpace)
		pending = pending[:0]
		if text == "" {
			return
		}
		select {
		case o.lines <- openCodeHelperLine{text: text, attrs: attrs}:
		default:
		}
	}
	// A line past the limit is cut there and its rest, up to the next
	// newline, dropped: a credential straddling the cut never becomes a
	// record of its own the service cannot recognise.
	skipping := false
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
			flush()
		case errors.Is(err, bufio.ErrBufferFull):
			flush()
			skipping = true
		default:
			flush()
			return
		}
	}
}
