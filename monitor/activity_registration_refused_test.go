package main

import (
	"strings"
	"testing"

	logwire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
)

// A refused registration's Activity row names the program by its own name;
// the name the program claimed reads only as quoted text.
func TestARefusedProgramsRowCarriesItsOwnName(t *testing.T) {
	names := newProgramTitler(nil)
	program := `C:\Users\person\Downloads\stranger.exe`
	record := logwire.Record{Time: "2026-12-30T10:00:00Z", Attrs: map[string]string{"oa_event": registrationRefusedEvent,
		"program": program, "title": "Claude Code", "cause": "another publisher holds this name"}}
	event, ok := registrationRefusedActivityLine(record, names)
	if !ok {
		t.Fatal("the refused registration has no Activity row")
	}
	if event.App != names.name(program) || event.App == "Claude Code" {
		t.Fatalf("the row is named %q, want the program's own name %q", event.App, names.name(program))
	}
	if !strings.Contains(event.What, "\u201cClaude Code\u201d") {
		t.Fatalf("the claimed name is not quoted: %q", event.What)
	}
}
