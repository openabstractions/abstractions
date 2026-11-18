package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-resource/go/instrument"
	resourceservice "github.com/openabstractions/abstraction-resource/go/service"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	router "github.com/openabstractions/abstraction-router/go"
)

// RES-L7, RIGHTS-R23: the runtime's own resource composition over its own
// rights ends a card lease, kept in the lease book across a restart, inside
// the revoke call that removes its permit.
func TestRevokeEndsTheRuntimesCardLeaseInsideTheRevokeCall(t *testing.T) {
	state := t.TempDir()
	r := testRights(t, state)
	if err := r.install([]string{resourceservice.ActionHold}, nil); err != nil {
		t.Fatal(err)
	}
	subject := rwire.Subject{Account: r.owner, Program: standingProgram(t, t.TempDir())}
	if err := r.policy.Set(subject, resourceservice.ActionHold, instrument.Card0, true); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	book := map[string]any{"profile": "abstraction.resource/leases@1", "leases": []map[string]any{{
		"id": "lease-1", "resource": instrument.Card0, "amount": 1 << 20, "program": subject.Program, "account": subject.Account,
		"since": now, "renew_by": now.Add(time.Hour)}}}
	data, err := json.Marshal(book)
	if err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(state, "resources")
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, leaseBookFile), data, 0o600); err != nil {
		t.Fatal(err)
	}
	composed := composeResources(state, router.New(), r, nil, func(err error) { t.Error(err) })
	t.Cleanup(composed.close)
	if composed.book == nil || len(composed.book.Leases()) != 1 {
		t.Fatal("the kept card lease was not read back")
	}
	if err := r.policy.Revoke(subject, resourceservice.ActionHold, instrument.Card0); err != nil {
		t.Fatal(err)
	}
	if left := composed.book.Leases(); len(left) != 0 {
		t.Fatalf("the revoke returned with card leases %v", left)
	}
}
