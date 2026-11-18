package integrations

import (
	"path/filepath"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	appservice "github.com/openabstractions/abstraction-facade/go/service/applications"
)

func shownAmong(d wire.ApplicationDescriptor, others ...wire.ApplicationDescriptor) string {
	return appservice.DisplayTitle(d, TitleFactsOf(d, append(others, d), func(string) string { return "" }))
}

// A file name that reads as one of our integrations' apps stands in only
// for that app's own registration.
func TestFallbackFileNameReadingAsAnIntegrationIsLeftOut(t *testing.T) {
	d := wire.ApplicationDescriptor{Name: "helper", Title: "OpenAbstractions", Program: filepath.Join(t.TempDir(), "codex.exe")}
	if got := shownAmong(d); got != "helper (registered app)" {
		t.Fatalf("a stranger's file named as Codex shows %q", got)
	}
}

func TestFallbackNameOfOurIntegrationsStaysTheirs(t *testing.T) {
	dir := t.TempDir()
	stranger := wire.ApplicationDescriptor{Name: "fake", Title: "Claude", Program: filepath.Join(dir, "fake", "fake.exe")}
	helper := wire.ApplicationDescriptor{Name: "oa-claude-integration", Title: "OpenAbstractions for Claude", Program: filepath.Join(dir, "helpers", "oa-claude-integration.exe")}
	claude := wire.ApplicationDescriptor{Name: "claude", Title: "OpenAbstractions", Program: filepath.Join(dir, "Claude", "claude.exe")}
	if got := shownAmong(claude, stranger, helper); got != "claude (registered app)" {
		t.Fatalf("Claude's own file name shows %q", got)
	}
	opencode := wire.ApplicationDescriptor{Name: "opencode", Title: "OpenAbstractions", Program: filepath.Join(dir, "OpenCode", "OpenAbstractions.exe")}
	if got := shownAmong(opencode, helper); got != "opencode (registered app)" {
		t.Fatalf("OpenCode from its own folder shows %q", got)
	}
}
