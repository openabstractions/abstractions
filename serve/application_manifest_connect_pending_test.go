package main

import (
	"context"
	"strings"
	"testing"

	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/grants"
	rights "github.com/openabstractions/abstraction-rights/go"
)

func pendingConnectGateway(t *testing.T) *applicationV3Gateway {
	t.Helper()
	catalog, err := grants.SelectorPermissionDefinitions(grants.SelectorServices{})
	if err != nil {
		t.Fatal(err)
	}
	return &applicationV3Gateway{
		policy:  &runtimeRights{policy: &rights.DecisionPolicy{Definitions: catalog}},
		pending: startPendingConnects(t.TempDir(), func(err error) { t.Error(err) }),
	}
}

func pendingEntry(g *applicationV3Gateway, name string) (pendingConnect, bool) {
	g.pending.mu.Lock()
	defer g.pending.mu.Unlock()
	e, ok := g.pending.entries[name]
	return e, ok
}

// A Connect that wrote one rule and deferred its chat records that one slot
// as held, whatever the receipt holds when the record is written. An Undo
// that lands between the write and the record then withdraws the chat rule.
func TestPendingConnectHoldsTheSlotsItsConnectWrote(t *testing.T) {
	g := pendingConnectGateway(t)
	revision := strings.Repeat("ab", 24)
	requests := []registrationwire.RequestedPermission{
		starterRequest(grants.NotificationPostAction, `"account"`),
		starterRequest(grants.CompleteAction, `"host:modelhost"`),
	}
	facts := grants.TierFacts{LocalServer: func(string) bool { return false }}
	if err := g.notePendingConnect(context.Background(), "chat-check", revision, revision, requests, facts, nil, 1); err != nil {
		t.Fatal(err)
	}
	e, ok := pendingEntry(g, "chat-check")
	if !ok || e.Held != 1 || len(e.Rules) != 1 {
		t.Fatalf("pending Connect %+v, %v; want one deferred rule after one held slot", e, ok)
	}
}

// A pending apply that finishes after the app was removed, or after a new
// registration replaced the Connect, leaves the record as removal or the new
// Connect left it.
func TestPendingApplyNeverRestoresAClearedRecord(t *testing.T) {
	g := pendingConnectGateway(t)
	old, current := strings.Repeat("ab", 24), strings.Repeat("cd", 24)
	waiting := []deferredRequest{{Action: grants.CompleteAction, Resource: "host:modelhost"}, {Action: grants.CompleteAction, Resource: "host:otherhost"}}
	requests := []registrationwire.RequestedPermission{
		starterRequest(grants.CompleteAction, `"host:modelhost"`),
		starterRequest(grants.CompleteAction, `"host:otherhost"`),
	}
	facts := grants.TierFacts{LocalServer: func(name string) bool { return name == "modelhost" }}
	applied := &pendingConnect{Revision: old, Rules: waiting, Held: 1}

	g.pending.note("chat-check", old, old, waiting, 1, false)
	g.pending.forget("chat-check")
	if err := g.notePendingConnect(context.Background(), "chat-check", old, old, requests, facts, applied, 1); err != nil {
		t.Fatal(err)
	}
	if e, ok := pendingEntry(g, "chat-check"); ok {
		t.Fatalf("an apply after the app's removal restored %+v", e)
	}

	g.pending.note("chat-check", current, current, waiting, 0, false)
	if err := g.notePendingConnect(context.Background(), "chat-check", old, old, requests, facts, applied, 1); err != nil {
		t.Fatal(err)
	}
	if e, ok := pendingEntry(g, "chat-check"); !ok || e.Revision != current || e.Held != 0 || len(e.Rules) != 2 {
		t.Fatalf("an apply of the replaced Connect left %+v, %v; want the new registration's record", e, ok)
	}
}
