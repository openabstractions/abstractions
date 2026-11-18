//go:build windows

package main

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/grants"
	rightspolicy "github.com/openabstractions/abstraction-rights/go"
)

// TestBoxOwnTakesTheProvenDeclarationsInOrder: box-own is configured for
// the apps whose proven declaration carries a box and an agent section; the
// unsigned test runtime, which trusts no declaration, configures none. The
// revision label names the configured apps in order.
func TestBoxOwnTakesTheProvenDeclarationsInOrder(t *testing.T) {
	p, err := rightspolicy.LoadDecisionPolicy(filepath.Join(t.TempDir(), "rights.json"), []string{grants.ApplicationMessageRetainAction})
	closePolicyAtCleanup(t, p)
	if err != nil {
		t.Fatal(err)
	}
	r := &runtimeRights{policy: p}
	if err := r.configureBoxOwn(t.Context(), registration1459Directory(t, t.TempDir())); err != nil {
		t.Fatal(err)
	}
	if got := p.BoxOwnApplications(); len(got) != 0 {
		t.Fatalf("a runtime that trusts no declaration configured box-own for %q", got)
	}
	if err := r.configureBoxOwnApps([]string{openCodeBoxApplication}); err != nil {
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
	p, err := rightspolicy.LoadDecisionPolicy(filepath.Join(t.TempDir(), "rights.json"), []string{grants.ApplicationMessageRetainAction})
	closePolicyAtCleanup(t, p)
	if err != nil {
		t.Fatal(err)
	}
	r := &runtimeRights{policy: p}
	if err := r.configureBoxOwnApps([]string{"Not_A_Box", openCodeBoxApplication}); err != nil {
		t.Fatalf("one bad declaration name stopped the start: %v", err)
	}
	if got := p.BoxOwnApplications(); !slices.Equal(got, []string{openCodeBoxApplication}) {
		t.Fatalf("box-own covers %q", got)
	}
}
