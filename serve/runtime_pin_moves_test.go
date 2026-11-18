package main

import (
	"testing"

	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// The runtime's own start makes a moved image pin wake message progress.
func TestRuntimeStartWakesMessagesOnAPinMove(t *testing.T) {
	options, _ := isolatedRuntime(t)
	policy, err := composeRights(options)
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
	progress := &host.messages.progress
	progress.take()
	select {
	case <-progress.wake:
	default:
	}
	policy.policy.PinMoved(rights.Subject{Account: policy.owner, Program: `C:\Apps\Agent\agent.exe`}, "")
	select {
	case <-progress.wake:
	case <-t.Context().Done():
		t.Fatal("a moved pin did not wake message progress")
	}
	if _, _, _, all, _ := progress.take(); !all {
		t.Fatal("a moved pin woke progress without asking for every record")
	}
}
