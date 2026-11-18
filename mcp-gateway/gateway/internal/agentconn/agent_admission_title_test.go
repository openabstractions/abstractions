package agentconn

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// The title a sentence names is one line: control and format characters
// dropped, space folded, and at most titleRunes runes.
func TestTheRecordedTitleIsOneLine(t *testing.T) {
	t.Cleanup(func() { applicationTitle.Store(nil) })
	SetApplicationTitle("Open\x1b[31m\u200bCode\n  integration")
	if got := hostedTitle(); got != "Open[31mCode integration" {
		t.Fatalf("title %q", got)
	}
	SetApplicationTitle(strings.Repeat("a", 200))
	if got := hostedTitle(); utf8.RuneCountInString(got) != titleRunes || !strings.HasSuffix(got, "\u2026") {
		t.Fatalf("a long title became %q", got)
	}
}
