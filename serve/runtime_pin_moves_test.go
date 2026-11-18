package main

import (
	"strings"
	"testing"

	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// The runtime's own start makes a moved image pin wake message progress.
func TestRuntimeStartWakesMessagesOnAPinMove(t *testing.T) {
	skipWithoutScreenSession(t)
	options, _ := isolatedRuntime(t)
	policy, err := composeRights(options)
	closeRightsAtCleanup(t, policy)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(policy.close)
	host, _, err := composeApplications(t.Context(), options, policy, func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { host.Close() })
	if host.messages == nil {
		t.Fatal("the start opened no message store")
	}
	if policy.policy.PinMoved == nil {
		t.Fatal("the start gave Rights no follower for moved pins")
	}
	// A pass runs only over waiting messages. One waiting pointer whose
	// record is gone gives each broad wake one pass and no retry.
	host.messages.expiry.mu.Lock()
	host.messages.expiry.addActive(messagePointer{Key: strings.Repeat("ab", 32), Token: strings.Repeat("cd", 16)})
	host.messages.expiry.mu.Unlock()
	passes := make(chan struct{}, 64)
	host.messages.inspect = func(op string, _ int) {
		if op == "progress_pass_done" {
			passes <- struct{}{}
		}
	}
	ctx, cancel := testWaitContext(t, t.Context())
	defer cancel()
	served := make(chan error, 1)
	go func() { served <- host.Serve(ctx) }()
	pass := func(what string) {
		t.Helper()
		select {
		case <-passes:
		case err := <-served:
			t.Fatal(what, "the host ended", err)
		case <-ctx.Done():
			t.Fatal(what)
		}
	}
	pass("the served host made no first pass")
	policy.policy.PinMoved(rights.Subject{Account: policy.owner, Program: `C:\Apps\Agent\agent.exe`}, "")
	pass("a moved pin did not wake message progress")
}
