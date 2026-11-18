package main

import (
	"bytes"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"testing"

	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// A refused announce or inbox open logs the call, the target, the caller,
// the outcome and the rule.
func TestPresenceRefusalLineNamesCallerOutcomeAndRule(t *testing.T) {
	var out bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&out, nil))
	logger.Info("presence: refused", presenceRefusalAttrs("inbox_open", "native-ctx", "S-1-5-21-1", `C:\Program Files\OpenAbstractions\integrations\oa-codex-integration\oa-codex-integration.exe`, "forbidden", "enrollment", errors.New("enrollment changed"))...)
	line := out.String()
	for _, want := range []string{"call=inbox_open", "target=native-ctx", "account=S-1-5-21-1", "oa-codex-integration.exe", "outcome=forbidden", "rule=enrollment", `cause="enrollment changed"`} {
		if !strings.Contains(line, want) {
			t.Fatalf("line %q lacks %q", line, want)
		}
	}
	out.Reset()
	logger.Info("presence: refused", presenceRefusalAttrs("inbox_open", "native-ctx", "S-1-5-21-1", `C:\Program Files\OpenAbstractions\integrations\oa-codex-integration\oa-codex-integration.exe`, "ended", "chat_binding", errors.New("messages: chat enrollment ended"))...)
	line = out.String()
	for _, want := range []string{"call=inbox_open", "outcome=ended", "rule=chat_binding", `cause="messages: chat enrollment ended"`} {
		if !strings.Contains(line, want) {
			t.Fatalf("ended line %q lacks %q", line, want)
		}
	}
}

// A program that repeats a refused call, or tries many names, writes a
// bounded number of lines; another account's caller is logged without its
// program path.
func TestARepeatedRefusalWritesOneLine(t *testing.T) {
	var out bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&out, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	d := &applicationDirectory{owner: "S-1-5-21-1"}
	own := rights.Subject{Account: d.owner, Program: `C:\apps\retry.exe`}
	for range 50 {
		d.refusalLogged(own, ActionApplicationAnnounce, "app:one", "no permission")
	}
	if n := strings.Count(out.String(), "\n"); n != 1 {
		t.Fatalf("50 repeats of one refused call wrote %d lines", n)
	}
	for n := range 200 {
		d.refusalLogged(own, ActionApplicationAnnounce, "app:"+strconv.Itoa(n), "no permission")
	}
	if n := strings.Count(out.String(), "\n"); n != refusedResources {
		t.Fatalf("200 refused names wrote %d lines, want %d", n, refusedResources)
	}
	out.Reset()
	d.refusalLogged(rights.Subject{Account: "S-1-5-21-2", Program: `C:\Users\other\app.exe`}, ActionApplicationAnnounce, "app:one", "the caller is not this account's program")
	if line := out.String(); line == "" || strings.Contains(line, "other") {
		t.Fatalf("another account's refusal: %q", line)
	}
}
