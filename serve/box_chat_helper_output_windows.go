package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	"io"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/openabstractions/abstraction-facade/go/client"
)

// A chat helper's standard error becomes OA logging records of this launcher,
// one per line (logging ruling C1 of 2026-11-23, A9 of 2026-11-22). The
// launcher is a client of the runtime and attests only itself: each record
// names the helper program, its process and the stream, which the launch
// knows; the line's content names nothing. The service redacts each record
// on admission (LOG-S19). No file keeps the lines. Without the logging
// service the lines are dropped and the helpers run as before.

const (
	// boxChatHelperLineLimit cuts a line without an end.
	boxChatHelperLineLimit = 16 << 10
	// boxChatHelperQueue bounds the lines waiting for OA logging.
	boxChatHelperQueue = 256
	// boxChatHelperRetry is how long lines are dropped after OA logging
	// failed.
	boxChatHelperRetry = 30 * time.Second
)

type boxChatHelperLine struct {
	text  string
	attrs map[string]string
}

// boxChatHelperOutput writes the helpers' lines through this launcher's
// logging client without holding up a helper: a line that finds the queue
// full, or arrives while logging is unavailable, is dropped.
type boxChatHelperOutput struct {
	lines chan boxChatHelperLine
}

func newBoxChatHelperOutput(ctx context.Context, machine *client.Machine) *boxChatHelperOutput {
	o := &boxChatHelperOutput{lines: make(chan boxChatHelperLine, boxChatHelperQueue)}
	if machine == nil {
		return o
	}
	go func() {
		var sink *client.SinkClient
		var retryAt time.Time
		for {
			var line boxChatHelperLine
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
				sink, retryAt = nil, time.Now().Add(boxChatHelperRetry)
			}
		}
	}()
	return o
}

// read queues each line of a helper's stream until it ends.
func (o *boxChatHelperOutput) read(r io.Reader, program string, pid int, stream string) {
	attrs := map[string]string{"output.program": program, "output.pid": strconv.Itoa(pid), "output.stream": stream}
	reader := bufio.NewReaderSize(r, boxChatHelperLineLimit)
	var pending []byte
	flush := func() {
		text := strings.TrimRightFunc(strings.ToValidUTF8(string(bytes.TrimRight(pending, "\r\n")), "�"), unicode.IsSpace)
		pending = pending[:0]
		if text == "" {
			return
		}
		select {
		case o.lines <- boxChatHelperLine{text: text, attrs: attrs}:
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
