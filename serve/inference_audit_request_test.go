package main

import (
	"errors"
	"testing"

	iclient "github.com/openabstractions/abstraction-inference/go/client"
)

// TestAuditCommandAsksThePersonOnce: a forbidden audit read asks the person
// once and reads again; a second forbidden answer is the command's refusal.
func TestAuditCommandAsksThePersonOnce(t *testing.T) {
	allowed := false
	asks := 0
	read := func(int64) (iclient.AuditPage, error) {
		if !allowed {
			return iclient.AuditPage{Outcome: iclient.AuditOutcomeForbidden}, nil
		}
		return iclient.AuditPage{Outcome: iclient.AuditOutcomePage, Entries: []iclient.AuditEntry{{Sequence: 1}}, Next: 2, AtEnd: true}, nil
	}
	entries, next, err := readAudit(0, 0, read, func() error { asks++; allowed = true; return nil })
	if err != nil || asks != 1 || len(entries) != 1 || next != 2 {
		t.Fatalf("after Allow: %v asks=%d entries=%d next=%d", err, asks, len(entries), next)
	}
	allowed, asks = false, 0
	_, _, err = readAudit(0, 0, read, func() error { asks++; return nil })
	var refused auditRefused
	if !errors.As(err, &refused) || string(refused) != "forbidden" || asks != 1 {
		t.Fatalf("a read still forbidden: %v asks=%d", err, asks)
	}
}
