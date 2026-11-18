package main

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
)

// An app that asks in a loop for a model no host serves gets one log line;
// the line comes again once the model was served in between.
func TestANoHostRefusalLogsOncePerModelAndCaller(t *testing.T) {
	p, _, _ := registry3LegacyFixture(t)
	var out bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&out, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	lines := func() int { return strings.Count(out.String(), "no host serves a model") }
	for range 3 {
		if why := p.waitingReason(t.Context(), "fixture-absent-model", "image"); why != "" {
			t.Fatalf("a model nothing names: %q", why)
		}
	}
	if got := lines(); got != 1 {
		t.Fatalf("three refusals wrote %d lines, want 1", got)
	}
	p.forgetLeftOut("fixture-absent-model")
	p.waitingReason(t.Context(), "fixture-absent-model", "image")
	if got := lines(); got != 2 {
		t.Fatalf("a refusal after the model was served wrote %d lines in all, want 2", got)
	}
}
