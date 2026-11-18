package main

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"strings"
	"time"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// messageRefused writes one line for a messages call that answers
// unavailable or unknown: the call, the step that refused and the error that
// step met. The line carries no message text, chat names, keys or paths.
func messageRefused(call, step string, outcome msg.Outcome, err error) {
	slog.Warn("messages: call refused", "call", call, "step", step, "outcome", outcome.String(), "cause", messageRefusedText(err))
}

// messageRefusedText is the text of err with every file path in its chain
// replaced by "<path>".
func messageRefusedText(err error) string {
	if err == nil {
		return "none"
	}
	text := err.Error()
	for _, path := range messageErrorPaths(err) {
		if path != "" {
			text = strings.ReplaceAll(text, path, "<path>")
		}
	}
	return text
}

func messageErrorPaths(err error) []string {
	var out []string
	var walk func(error)
	walk = func(e error) {
		if e == nil {
			return
		}
		var pathErr *fs.PathError
		var linkErr *os.LinkError
		switch {
		case errors.As(e, &pathErr) && pathErr == e:
			out = append(out, pathErr.Path)
		case errors.As(e, &linkErr) && linkErr == e:
			out = append(out, linkErr.Old, linkErr.New)
		}
		switch u := e.(type) {
		case interface{ Unwrap() error }:
			walk(u.Unwrap())
		case interface{ Unwrap() []error }:
			for _, inner := range u.Unwrap() {
				walk(inner)
			}
		}
	}
	walk(err)
	return out
}

// refusedAccept writes the refusal line of an acceptance step and returns
// out unchanged.
func (s *messageStore) refusedAccept(step string, err error, out msg.SendResult) msg.SendResult {
	messageRefused("accept", step, out.Outcome, err)
	return out
}

// messageContextCause names the state of the call's context for a refusal
// line whose step gives no error of its own.
func messageContextCause(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if deadline, ok := ctx.Deadline(); ok && !time.Now().Before(deadline) {
		return context.DeadlineExceeded
	}
	return errMessageCallTimeLeft
}

var errMessageCallTimeLeft = errors.New("the call's time remains")
