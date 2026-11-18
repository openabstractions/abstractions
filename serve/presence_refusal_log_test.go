package main

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"testing"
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
