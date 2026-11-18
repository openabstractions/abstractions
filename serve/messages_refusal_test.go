package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"strings"
	"testing"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

func TestMessageRefusedLineNamesStepWithoutPaths(t *testing.T) {
	var out bytes.Buffer
	prior := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&out, nil)))
	defer slog.SetDefault(prior)

	path := `C:\Users\person\AppData\Local\OpenAbstractions\messages\ids\abc.json`
	err := fmt.Errorf("messages: read: %w", errors.Join(&fs.PathError{Op: "open", Path: path, Err: fs.ErrPermission}, context.DeadlineExceeded))
	messageRefused("reply", "question_read", msg.OutcomeUnavailable, err)

	line := out.String()
	if strings.Count(line, "\n") != 1 || strings.Contains(line, `person`) || !strings.Contains(line, "step=question_read") ||
		!strings.Contains(line, "outcome=unavailable") || !strings.Contains(line, "<path>") || !strings.Contains(line, "deadline exceeded") {
		t.Fatalf("refusal line: %q", line)
	}
}
