package main

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	fwire "github.com/openabstractions/abstraction-facade/go-core/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/grants"
)

// A question's details name the app that registered its source and that
// app's publisher; a source the person set up names nobody.

// programPath is an absolute program path of this platform's spelling:
// a Windows path is relative elsewhere and names no program there.
func programPath(folder, name string) string {
	if runtime.GOOS == "windows" {
		return `C:\` + folder + `\` + name
	}
	return "/" + folder + "/" + name
}

func TestQuestionDetailsNameTheRegisteringApp(t *testing.T) {
	saved := sourcePublisher
	t.Cleanup(func() { sourcePublisher = saved })
	sourcePublisher = func(program string) string {
		if program == programPath("apps", "comfy.exe") {
			return "Comfy Org"
		}
		return "Unknown publisher"
	}
	names := &programTitler{
		registered: []fwire.ApplicationEntry{
			{Scope: fwire.ScopeLocal, Descriptor: fwire.ApplicationDescriptor{Name: "comfy", Title: "ComfyUI", Program: programPath("apps", "comfy.exe")}},
			{Scope: fwire.ScopeLocal, Descriptor: fwire.ApplicationDescriptor{Name: "old", Title: "OpenAbstractions", Program: programPath("apps", "old.exe")}},
		},
		providers: []providerState{
			{DeclarationState: fwire.DeclarationState{Declaration: fwire.Declaration{Name: "comfy", Program: programPath("apps", "comfy.exe")}}},
			{DeclarationState: fwire.DeclarationState{Declaration: fwire.Declaration{Name: "stray", Program: programPath("gone", "stray.exe")}}},
			{DeclarationState: fwire.DeclarationState{Declaration: fwire.Declaration{Name: "old", Program: programPath("apps", "old.exe")}}},
			{DeclarationState: fwire.DeclarationState{Declaration: fwire.Declaration{Name: "twice", Program: programPath("apps", "comfy.exe")}}},
			{DeclarationState: fwire.DeclarationState{Declaration: fwire.Declaration{Name: "twice", Program: programPath("apps", "old.exe")}}},
			{DeclarationState: fwire.DeclarationState{DeclaredBy: "operator", Declaration: fwire.Declaration{Name: "deepseek",
				Host: &fwire.DeclarationHost{Hosted: true, Base: "https://api.deepseek.com"}}}},
		},
	}
	for resource, want := range map[string]string{
		"comfy":    "Registered by ComfyUI \u00b7 Comfy Org",
		"stray":    "Registered by an unknown app \u00b7 Unknown publisher",
		"old":      "Registered by old (registered app) \u00b7 Unknown publisher",
		"twice":    "Registered by an unknown app \u00b7 Unknown publisher",
		"deepseek": "",
		"nobody":   "",
	} {
		if got := names.sourceRegistrantLine(questionSource(grants.ModelLookupAction, resource)); got != want {
			t.Errorf("%s: details line %q, want %q", resource, got, want)
		}
	}
}

// The publisher check never holds the popup: while it runs the line names
// the app alone, and "Unknown publisher" appears only after a finished check.
func TestSourcePublisherNeverWaits(t *testing.T) {
	program := filepath.Join(t.TempDir(), "unchecked.exe")
	if err := os.WriteFile(program, []byte("first"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A check that already finished answers for that file version; the
	// background check is never started for it.
	sourcePublisherChecks.Store(programCacheKey(program), true)
	sourcePublishers.Store(programCacheKey(program), "Old Signer")
	if got := sourcePublisher(program); got != "Old Signer" {
		t.Fatalf("a checked file reads %q", got)
	}
	// Replace the file: the original moves aside and another file takes
	// its path.
	if err := os.Rename(program, program+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(program, []byte("replaced"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The replaced file's check is held so the pending answer is read.
	sourcePublisherChecks.Store(programCacheKey(program), true)
	if got := sourcePublisher(program); got != "" {
		t.Fatalf("a replaced file reads %q before its new check ends", got)
	}
	saved := sourcePublisher
	t.Cleanup(func() { sourcePublisher = saved })
	sourcePublisher = func(string) string { return "" }
	names := &programTitler{
		registered: []fwire.ApplicationEntry{{Scope: fwire.ScopeLocal, Descriptor: fwire.ApplicationDescriptor{Name: "comfy", Title: "ComfyUI", Program: programPath("apps", "comfy.exe")}}},
		providers:  []providerState{{DeclarationState: fwire.DeclarationState{Declaration: fwire.Declaration{Name: "comfy", Program: programPath("apps", "comfy.exe")}}}},
	}
	if got := names.sourceRegistrantLine("comfy"); got != "Registered by ComfyUI" {
		t.Errorf("pending line reads %q", got)
	}
}
