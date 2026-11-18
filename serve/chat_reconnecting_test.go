package main

import (
	"context"
	"fmt"
	"testing"

	identity "github.com/openabstractions/abstraction-identity"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// chatReconnects is chatReconnecting with every read answered.
func chatReconnects(t *testing.T, d *applicationDirectory, application, chat string) bool {
	t.Helper()
	reconnecting, err := d.chatReconnecting(t.Context(), application, chat)
	if err != nil {
		t.Fatal(err)
	}
	return reconnecting
}

// Where the running helpers cannot be listed or watched, as on a platform
// whose identity answers ErrNoBinding, a chat without a live inbox reads
// closed and is decided as before: no message waits on a helper that is
// not known.
func TestReconnectingWithoutProcessBindingDecidesAsBefore(t *testing.T) {
	self, err := identity.SelfProcess()
	if err != nil {
		t.Skipf("this platform reads no process of its own: %v", err)
	}
	listed, watched := reconnectHelperProcesses, watchReconnectEnd
	t.Cleanup(func() { reconnectHelperProcesses, watchReconnectEnd = listed, watched })
	for _, c := range []struct {
		name  string
		list  func(context.Context, *applicationDirectory, string) ([]identity.Process, error)
		watch func(context.Context, identity.Process) (<-chan struct{}, error)
	}{
		{"list", func(context.Context, *applicationDirectory, string) ([]identity.Process, error) {
			return nil, fmt.Errorf("%w: listing", identity.ErrNoBinding)
		}, watched},
		{"watch", func(context.Context, *applicationDirectory, string) ([]identity.Process, error) {
			return []identity.Process{self}, nil
		}, func(context.Context, identity.Process) (<-chan struct{}, error) {
			return nil, fmt.Errorf("%w: watching", identity.ErrNoBinding)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			reconnectHelperProcesses, watchReconnectEnd = c.list, c.watch
			d, err := openApplications(t.Context(), t.TempDir(), "acct", func(context.Context, rights.Subject, string, string) (bool, error) { return true, nil }, admitEveryImage)
			if err != nil {
				t.Fatal(err)
			}
			if chatReconnects(t, d, "example", "chat-a") {
				t.Fatal("a chat whose helpers are not known waits as reconnecting")
			}
			if live, why := d.messageReceiverLive(t.Context(), "example", "chat-a"); live || why != "receiver_not_connected" {
				t.Fatalf("the sender reads %v %q", live, why)
			}
		})
	}
}

// A launcher's roster settles its process as a reconnect candidate only
// when the roster is complete; an incomplete roster leaves it waiting.
func TestLauncherCompleteRosterSettles(t *testing.T) {
	self, err := identity.SelfProcess()
	if err != nil {
		t.Skipf("this platform reads no process of its own: %v", err)
	}
	d, err := openApplications(t.Context(), t.TempDir(), "acct", func(context.Context, rights.Subject, string, string) (bool, error) { return true, nil }, admitEveryImage)
	if err != nil {
		t.Fatal(err)
	}
	d.mu.Lock()
	defer d.unlock()
	d.addReconnectCandidateLocked("example", self, d.now())
	d.launcherRosterLocked("example", self, false)
	if len(d.reconnect.candidates["example"]) != 1 {
		t.Fatal("an incomplete roster settled the launcher")
	}
	d.launcherRosterLocked("example", self, true)
	if len(d.reconnect.candidates["example"]) != 0 {
		t.Fatal("a complete roster left the launcher reconnecting")
	}
}
