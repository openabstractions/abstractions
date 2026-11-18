//go:build windows

package main

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/grants"
	rightspolicy "github.com/openabstractions/abstraction-rights/go"
)

// TestBoxOwnListsTheCompiledPreviewOnAnUnsignedRuntime (ruling 2026-12-05
// batch-2 7(c)): the unsigned test runtime configures box-own for the
// compiled preview box only, and the revision label names the configured
// apps in order.
func TestBoxOwnListsTheCompiledPreviewOnAnUnsignedRuntime(t *testing.T) {
	p, err := rightspolicy.LoadDecisionPolicy(filepath.Join(t.TempDir(), "rights.json"), []string{grants.ApplicationMessageRetainAction})
	if err != nil {
		t.Fatal(err)
	}
	r := &runtimeRights{policy: p}
	if err := r.configureBoxOwn(t.Context(), registration1459Directory(t, t.TempDir())); err != nil {
		t.Fatal(err)
	}
	if got := p.BoxOwnApplications(); !slices.Equal(got, []string{openCodeBoxApplication}) {
		t.Fatalf("box-own covers %q", got)
	}
	if got := rightsRevisionLabel(p.BoxOwnApplications()); got != "openabstractions.user-runtime.rights/v1 box-own:opencode" {
		t.Fatalf("revision label %q", got)
	}
	if got := rightsRevisionLabel([]string{"another-app", "opencode"}); got != "openabstractions.user-runtime.rights/v1 box-own:another-app,opencode" {
		t.Fatalf("revision label %q", got)
	}
	if got := rightsRevisionLabel(nil); got != "openabstractions.user-runtime.rights/v1" {
		t.Fatalf("revision label %q", got)
	}
}

// TestBoxOwnSkipsADeclarationNameOutsideTheBoxGrammar: a kept box
// declaration whose name is no box application name is left out with one
// log line, and the runtime still configures the other apps (fail open).
func TestBoxOwnSkipsADeclarationNameOutsideTheBoxGrammar(t *testing.T) {
	previewBoxes["Not_A_Box"] = nil
	t.Cleanup(func() { delete(previewBoxes, "Not_A_Box") })
	p, err := rightspolicy.LoadDecisionPolicy(filepath.Join(t.TempDir(), "rights.json"), []string{grants.ApplicationMessageRetainAction})
	if err != nil {
		t.Fatal(err)
	}
	r := &runtimeRights{policy: p}
	if err := r.configureBoxOwn(t.Context(), registration1459Directory(t, t.TempDir())); err != nil {
		t.Fatalf("one bad declaration name stopped the start: %v", err)
	}
	if got := p.BoxOwnApplications(); !slices.Equal(got, []string{openCodeBoxApplication}) {
		t.Fatalf("box-own covers %q", got)
	}
}
