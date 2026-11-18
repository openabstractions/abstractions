//go:build windows

package main

import (
	"context"
	"errors"
	"testing"
	"time"

	appmodel "github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
)

// TestApplicationV3CallWhoseAuditFailsKeepsItsOutcome: the application ran
// the command and the audit sink refused its record. The caller hears the
// call's real outcome, applied, with reason audit:failed:refused (ruling
// 49.2).
func TestApplicationV3CallWhoseAuditFailsKeepsItsOutcome(t *testing.T) {
	f := newApplicationV3GatewayFixture(t)
	f.g.audit = func(context.Context, appmodel.CallRecord, string) error { return errAuditRefused }
	result, err := f.c.Call(receiptKey(61, time.Now()), appmodel.GatewayCall{Application: "fixture", Instance: f.instance, Tool: "note.read", Arguments: `{}`})
	if err != nil || result.Outcome != applications.OutcomeApplied || result.Reason != "audit:failed:refused" || result.Answer == nil || f.effects.Load() != 1 {
		t.Fatalf("a performed call whose audit failed: %+v %v", result, err)
	}
}

// TestApplicationV3SlowAuditEndsAtTheCallersDeadline: an audit write that
// takes 3 s ends at the call's deadline. The call keeps its outcome and
// names the failure. A caller that left without a deadline still has its
// record written.
func TestApplicationV3SlowAuditEndsAtTheCallersDeadline(t *testing.T) {
	written := make(chan struct{}, 1)
	g := &applicationV3Gateway{audit: func(ctx context.Context, _ appmodel.CallRecord, _ string) error {
		select {
		case <-time.After(3 * time.Second): // product wait: the slow audit write the ticket names
			written <- struct{}{}
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}}
	budget := time.Second
	if deadline, ok := t.Deadline(); ok && time.Until(deadline)/4 < budget {
		budget = time.Until(deadline) / 4
	}
	ctx, cancel := context.WithTimeout(t.Context(), budget)
	defer cancel()
	returned := applications.CallResult{Outcome: applications.OutcomeApplied}
	start := time.Now()
	g.writeAudit(ctx, appmodel.CallRecord{}, "", &returned)
	if took := time.Since(start); took >= 3*time.Second {
		t.Fatalf("the audit outlived the caller's deadline: %v", took)
	}
	if returned.Outcome != applications.OutcomeApplied || returned.Reason != "audit:failed:deadline" {
		t.Fatalf("slow audit: %+v", returned)
	}

	left, leave := context.WithCancel(t.Context())
	leave()
	returned = applications.CallResult{Outcome: applications.OutcomeApplied}
	g.writeAudit(left, appmodel.CallRecord{}, "", &returned)
	select {
	case <-written:
	default:
		t.Fatal("a caller that left cut its audit record")
	}
	if returned.Reason != "" {
		t.Fatalf("written audit: %+v", returned)
	}
	if !errors.Is(left.Err(), context.Canceled) {
		t.Fatal("the caller had not left")
	}
}
