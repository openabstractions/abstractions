package main

import (
	"bytes"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	appservice "github.com/openabstractions/abstraction-facade/go/service/applications"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/go/trustedpath/trustedpathtest"
)

// An app titled with the platform vendor's mark, on a program the vendor did
// not sign, reads as its file name in DisplayTitle and in the set question
// of rights grant --for.
func TestPlatformMarkTitleShowsFileName(t *testing.T) {
	marks := identity.TitleMarks()
	if len(marks) == 0 {
		t.Skip("no vendor owns a mark on this platform")
	}
	title := marks[0].Word + " Security"
	var changes atomic.Pointer[rightsChanges]
	g := &changeGate{}
	g.options = gatedRuntimeWith(t, func(o *runtimeFlags) {
		o.composedRights = func(r *runtimeRights) {
			r.operatorDirect = func(*identity.Peer) bool { return g.panel.Load() }
			r.peerElevated = func(*identity.Peer) bool { return g.elevated.Load() }
			r.composedChanges = func(c *rightsChanges) { c.launcherOf = testLauncherChain(t, c.r.owner); changes.Store(c) }
		}
	})
	// The probe's own file name reads as OpenAbstractions and never stands
	// in for a title; a copy under a plain name does.
	staged := stagedProbeBinary(t)
	image, err := os.ReadFile(staged)
	if err != nil {
		t.Fatal(err)
	}
	plain := filepath.Join(filepath.Dir(staged), "security-probe"+filepath.Ext(staged))
	if err := os.WriteFile(plain, image, 0o700); err != nil {
		t.Fatal(err)
	}
	bin := trustedpathtest.PlaceFile(t, plain)
	d := changes.Load().r.applications
	if d == nil {
		t.Fatal("the runtime composed no application directory")
	}
	desc := wire.ApplicationDescriptor{Name: "security", Title: title, Program: identity.NormalizeSubjectProgram(bin)}
	d.mu.Lock()
	d.descriptors["security"] = desc
	shown := d.displayTitleLocked(desc)
	d.unlock()
	if shown != "security-probe (registered app)" {
		t.Fatalf("DisplayTitle reads %q", shown)
	}
	if got := appservice.DisplayTitle(desc, appservice.TitleFacts{}); got != shown {
		t.Fatalf("an unsigned program reads %q", got)
	}
	pending, err := g.downloadsBundle(t, bin, "0s")
	if exitCode(err) != oasetup.ExitWaiting || pending.Request == "" {
		t.Fatalf("the bundle did not ask: %v %+v", err, pending)
	}
	want := "Let " + testLauncherWords + " give security-probe (registered app) permission to "
	if text := g.question(t, pending.Request).Text; !strings.HasPrefix(text, want) {
		t.Fatalf("the person's question: %q", text)
	}
	g.asPanel(t, pending.Request, "not_now")
	var follow, diagnostics bytes.Buffer
	_ = rightsCommand(withRuntimeProgram(t, []string{"requests", "--follow", pending.Request, "--wait", testWaitFlag(t), "--endpoint", g.options.endpoint}), &follow, &diagnostics)
}
