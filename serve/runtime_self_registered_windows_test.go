//go:build windows

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	identity "github.com/openabstractions/abstraction-identity"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// A descriptor may name the caller's program by another hard link and keeps
// its own spelling. A spelling through a junction is another program, so
// the caller cannot register it as its own.
func TestSelfRegistrationQuestionShowsTheBoundProgram(t *testing.T) {
	run := newSelfRegisteredRun(t)
	f := run.f
	root := t.TempDir()
	real := filepath.Join(root, "real")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	bound := filepath.Join(real, "editor.exe")
	if err := os.WriteFile(bound, []byte("editor"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	junction(t, link, real)
	alias := filepath.Join(root, "alias")
	if err := os.Mkdir(alias, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(bound, filepath.Join(alias, "editor.exe")); err != nil {
		t.Fatal(err)
	}
	caller := rwire.Subject{Account: f.answerer.Account, Program: identity.NormalizeSubjectProgram(bound)}
	through := wire.ApplicationDescriptor{Name: "editor", Program: filepath.Join(link, "editor.exe"), Title: "Editor", StartGuidance: "Open"}
	if r := run.d.register(run.ctx, caller, through); r.Outcome != wire.ApplicationOutcomeForbidden {
		t.Fatal("registering through a junction", r)
	}
	editor := wire.ApplicationDescriptor{Name: "editor", Program: filepath.Join(alias, "editor.exe"), Title: "Editor", StartGuidance: "Open"}
	if r := run.d.register(run.ctx, caller, editor); r.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal("registering through a hard link", r)
	}
	run.d.mu.Lock()
	v, ok := run.d.descriptors["editor"]
	run.d.mu.Unlock()
	if !ok || !strings.Contains(v.Program, `\alias\`) {
		t.Fatalf("the descriptor keeps its own spelling: %+v", v)
	}
}
