package main

import (
	"testing"

	"github.com/openabstractions/abstraction-facade/go/grants"
)

// A runtime stops while a Connect waits for its local server: the watcher
// ends with the host's lifetime, and Close returns.
func TestCloseEndsThePendingConnectWatcher(t *testing.T) {
	run := newRemovalRun(t)
	looked := make(chan struct{}, 1)
	g := &applicationV3Gateway{directory: run.d, asks: &runtimeAsks{tierFacts: grants.TierFacts{LocalServer: func(string) bool {
		select {
		case looked <- struct{}{}:
		default:
		}
		return false
	}}}}
	g.pending = startPendingConnects(t.TempDir(), func(err error) { t.Error(err) })
	g.pending.note("oa-codex-integration", "r1", "receipt", []deferredRequest{{Action: "inference.complete", Resource: "host:modelhost"}}, 0, false)
	recovery, stopRecovery := startInferenceRightsRecovery(nil, nil)
	t.Cleanup(stopRecovery)
	host := closableHost(&applicationsHost{directory: run.d})
	host.watchPendingConnects(g, recovery)
	select {
	case <-looked:
	case <-t.Context().Done():
	}
	closed := make(chan error, 1)
	go func() { closed <- host.Close() }()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatal(err)
		}
	case <-t.Context().Done():
		t.Fatal("Close did not return while a Connect was pending")
	}
}
