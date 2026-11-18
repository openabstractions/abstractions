package main

import (
	"path/filepath"
	"strings"
	"testing"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	identity "github.com/openabstractions/abstraction-identity"
)

// A first-use question on the Questions page names an app titled with the
// platform vendor's mark, on a program the vendor did not sign, by its file
// name.
func TestPlatformMarkTitleShowsFileName(t *testing.T) {
	marks := identity.TitleMarks()
	if len(marks) == 0 {
		t.Skip("no vendor owns a mark on this platform")
	}
	program := filepath.Join(t.TempDir(), "winsec.exe")
	entry := fwire.ApplicationEntry{Scope: fwire.ScopeLocal, Descriptor: fwire.ApplicationDescriptor{Name: "security", Title: marks[0].Word + " Security", Program: program}}
	sentence := firstUseSentence(trayPublisher{Names: newProgramTitler([]fwire.ApplicationEntry{entry})}, program, "abstraction.credentials/apply", "credential:deepseek")
	if !strings.HasPrefix(sentence, "winsec (registered app) wants to ") {
		t.Fatalf("the question reads %q", sentence)
	}
}

// A source an app declared names that app as DisplayTitle does, by program
// and by registered name.
func TestSourceTitleOfAMarkedAppShowsFileName(t *testing.T) {
	marks := identity.TitleMarks()
	if len(marks) == 0 {
		t.Skip("no vendor owns a mark on this platform")
	}
	program := filepath.Join(t.TempDir(), "winsec.exe")
	entry := fwire.ApplicationEntry{Scope: fwire.ScopeLocal, Descriptor: fwire.ApplicationDescriptor{Name: "security", Title: marks[0].Word + " Security", Program: program}}
	titler := newProgramTitler([]fwire.ApplicationEntry{entry})
	if got := titler.manifestTitle(program); got != "winsec (registered app)" {
		t.Fatalf("by program the source reads %q", got)
	}
	if got := titler.registeredTitle("security"); got != "winsec (registered app)" {
		t.Fatalf("by name the source reads %q", got)
	}
}
