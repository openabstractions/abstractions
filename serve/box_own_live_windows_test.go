//go:build windows

package main

import (
	"context"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	legacy "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	rightspolicy "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
)

// TestBoxOwnFollowsTheKeptDeclarationsWhileRunning: on a policy whose
// revision decisions already run, an app kept while its declaration is not
// trusted gets no box-own default; it joins once the declaration is trusted,
// without a restart; a member's refused box refreshes nothing; a Panel
// manifest that does not parse keeps the membership, and a completed refusal
// of the declaration takes it away; turning
// the app off takes the default away before the change answers, and the
// box's next retain is refused; two changes at once end with the state of
// the last commit.
func TestBoxOwnFollowsTheKeptDeclarationsWhileRunning(t *testing.T) {
	run, subject, program := newPanelRun(t)
	panel := fixturePanelManifest()
	panel.Box = &registrationwire.BoxDeclaration{Widenings: []registrationwire.BoxWidening{
		{Kind: "write-attributes", Reason: "The host writes module attributes"},
	}}
	writePanelImage(t, program, registrationwire.EncodePanelManifest(panel))
	var trusted atomic.Bool
	run.d.panelProof = func(context.Context, string) error {
		if trusted.Load() {
			return nil
		}
		return oasetup.ErrImageUntrusted
	}
	p, err := rightspolicy.LoadDecisionPolicy(filepath.Join(t.TempDir(), "rights.json"), []string{grants.ApplicationMessageRetainAction})
	closePolicyAtCleanup(t, p)
	if err != nil {
		t.Fatal(err)
	}
	r := &runtimeRights{policy: p}
	if err := r.configureBoxOwn(run.ctx, run.d); err != nil {
		t.Fatal(err)
	}
	if err := p.EnableRevisionDecisions(rightsRevisionLabel(p.BoxOwnApplications())); err != nil {
		t.Fatal(err)
	}
	refresh := func(ctx context.Context, app string) bool { return r.refreshBoxOwnFor(ctx, run.d, app) }
	run.d.boxOwnRefresh.Store(&refresh)
	box := rwire.Subject{Account: subject.Account, Program: "box:" + fixturePanelApp + "/0123456789abcdef"}
	retains := func() bool {
		ctx := context.WithValue(run.ctx, boxRetainScopeKey{}, box)
		d := p.DecideForAtLeastRevisionContext(ctx, box, grants.ApplicationMessageRetainAction, "app:"+fixturePanelApp, "")
		return d.Decision.Outcome == rwire.DecisionOutcomePermitted
	}
	member := func(want bool) {
		t.Helper()
		got := p.BoxOwnApplications()
		if want != slices.Equal(got, []string{fixturePanelApp}) || !want && len(got) != 0 {
			t.Fatalf("box-own covers %q, want member %v", got, want)
		}
		if retains() != want {
			t.Fatalf("the box's retain decision is %v, want %v", !want, want)
		}
	}
	enabled := func() bool {
		run.d.mu.RLock()
		defer run.d.mu.RUnlock()
		return run.d.v3.entries[fixturePanelApp].State == "enabled"
	}

	if out := run.d.registerApplicationV3(run.ctx, subject, fileid.Self, program, ""); out.Outcome != legacy.ApplicationOutcomeApplied {
		t.Fatalf("registration: %+v", out)
	}
	waitDirectory(t, run.d, enabled)
	member(false)
	trusted.Store(true)
	if !run.d.refreshBoxOwn(run.ctx, fixturePanelApp) {
		t.Fatal("a declaration that is trusted now did not join")
	}
	member(true)
	// A refused box of an app on the list refreshes nothing.
	r.boxOwn.mu.Lock()
	again := run.d.refreshBoxOwn(run.ctx, fixturePanelApp)
	r.boxOwn.mu.Unlock()
	if again {
		t.Fatal("a member's refused box refreshed the list")
	}
	// A Panel manifest that does not parse keeps the membership.
	run.d.mu.Lock()
	f := run.d.v3.files[fixturePanelApp]
	panelBytes := f.Panel
	f.Panel = []byte("{")
	run.d.v3.files[fixturePanelApp] = f
	run.d.mu.Unlock()
	run.d.refreshBoxOwn(run.ctx, "")
	member(true)
	run.d.mu.Lock()
	f.Panel = panelBytes
	run.d.v3.files[fixturePanelApp] = f
	run.d.mu.Unlock()
	// A completed proof that refuses the declaration takes the app off; the
	// registration's revision moved, so the member is proven again.
	trusted.Store(false)
	r.boxOwn.mu.Lock()
	delete(r.boxOwn.proven, fixturePanelApp)
	r.boxOwn.mu.Unlock()
	run.d.refreshBoxOwn(run.ctx, "")
	member(false)
	trusted.Store(true)
	run.d.refreshBoxOwn(run.ctx, "")
	member(true)

	run.d.operator = func(p string) bool { return identity.SameSubjectProgram(p, run.f.panel.Program) }
	change := func(state string) legacy.ApplicationOutcome {
		run.d.mu.RLock()
		revision := run.d.v3.entries[fixturePanelApp].Revision
		run.d.mu.RUnlock()
		return run.d.changeApplicationV3(run.ctx, run.f.panel, fixturePanelApp, revision, state).Outcome
	}
	if out := change("disabled"); out != legacy.ApplicationOutcomeApplied {
		t.Fatalf("turn off: %v", out)
	}
	member(false)
	if out := change("enabled"); out != legacy.ApplicationOutcomeApplied {
		t.Fatalf("turn on: %v", out)
	}
	member(true)

	var wg sync.WaitGroup
	for _, state := range []string{"disabled", "enabled", "disabled", "enabled", "disabled"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for change(state) == legacy.ApplicationOutcomeConflict {
			}
		}()
	}
	wg.Wait()
	member(enabled())

	if !enabled() {
		if out := change("enabled"); out != legacy.ApplicationOutcomeApplied {
			t.Fatalf("turn on: %v", out)
		}
	}
	if out := change("remove"); out != legacy.ApplicationOutcomeApplied {
		t.Fatalf("remove: %v", out)
	}
	member(false)
}
