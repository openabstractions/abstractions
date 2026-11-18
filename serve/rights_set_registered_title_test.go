package main

import (
	"bytes"
	"strings"
	"sync/atomic"
	"testing"

	identity "github.com/openabstractions/abstraction-identity"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
)

// A registered app's set question names it by its display title, and a
// title that reads as OpenAbstractions shows as its file name.
func TestSetQuestionNamesTheRegisteredApp(t *testing.T) {
	var changes atomic.Pointer[rightsChanges]
	g := &changeGate{}
	g.options = gatedRuntimeWith(t, func(o *runtimeFlags) {
		o.composedRights = func(r *runtimeRights) {
			r.operatorDirect = func(*identity.Peer) bool { return g.panel.Load() }
			r.peerElevated = func(*identity.Peer) bool { return g.elevated.Load() }
			r.composedChanges = func(c *rightsChanges) { c.launcherOf = testLauncherChain(t, c.r.owner); changes.Store(c) }
		}
	})
	bin := probeBinary(t)
	d := changes.Load().r.applications
	if d == nil {
		t.Fatal("the runtime composed no application directory")
	}
	for _, tc := range []struct{ title, want string }{
		{"Chat Check", "Let " + testLauncherWords + " give Chat Check permission to "},
		{"OpenAbstractions Helper", "Let " + testLauncherWords + " give openabstractions-probe (registered app) permission to "},
	} {
		d.mu.Lock()
		d.descriptors["chatcheck"] = wire.ApplicationDescriptor{Name: "chatcheck", Title: tc.title, Program: identity.NormalizeSubjectProgram(bin)}
		d.unlock()
		pending, err := g.downloadsBundle(t, bin, "0s")
		if exitCode(err) != exitWaiting || pending.Request == "" {
			t.Fatalf("%s: the bundle did not ask: %v %+v", tc.title, err, pending)
		}
		if text := g.question(t, pending.Request).Text; !strings.HasPrefix(text, tc.want) {
			t.Fatalf("%s: the person's question: %q", tc.title, text)
		}
		g.asPanel(t, pending.Request, "not_now")
		var follow, diagnostics bytes.Buffer
		_ = rightsCommand(withRuntimeProgram(t, []string{"requests", "--follow", pending.Request, "--wait", testWaitFlag(t), "--endpoint", g.options.endpoint}), &follow, &diagnostics)
	}
}
