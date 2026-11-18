//go:build windows

package main

import (
	"context"
	"errors"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	askswire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	"github.com/openabstractions/abstraction-identity/listen"

	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

type capturedLogs struct {
	mu      sync.Mutex
	records []logstore.Record
}

func (c *capturedLogs) Write(r logstore.Record) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	// The Asks question records have their own test
	// (TestRuntimeAsksLogsOneRaisedAndOneSettledRecord).
	if r.Msg != questionLogMessage {
		c.records = append(c.records, r)
	}
	return nil
}

func capturePermissionReportFailure(t *testing.T, a *runtimeAsks, failure error) func(string) {
	t.Helper()
	var mu sync.Mutex
	var diagnostics []string
	report := a.report
	a.report = func(err error) {
		if report != nil {
			report(err)
		}
		message := err.Error()
		if strings.Contains(message, failure.Error()) {
			mu.Lock()
			diagnostics = append(diagnostics, message)
			mu.Unlock()
		}
	}
	return func(want string) {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		if len(diagnostics) != 1 || diagnostics[0] != "asks: typed permission: "+want+": "+failure.Error() {
			t.Fatalf("expected one applied report diagnostic for %q, got %q", want, diagnostics)
		}
	}
}

// failMetaHolderRefresh injects an unavailable preparation before the save.
func failMetaHolderRefresh(f *messagesObserveRun, n int32) (restore func()) {
	policy := f.run.f.a.rights.policy
	refresh := policy.RefreshMetaHolder
	var calls atomic.Int32
	policy.RefreshMetaHolder = func(ctx context.Context) error {
		if calls.Add(1) == n {
			return errors.New("messages: target preparation unavailable")
		}
		if refresh == nil {
			return nil
		}
		return refresh(ctx)
	}
	return func() { policy.RefreshMetaHolder = refresh }
}

const fixtureMessageSaveRefused = closedError("fixture: native Messages save refused")

func refusePinnedMessageSaveOnce() func() error {
	checked := false
	return func() error {
		if !checked {
			checked = true
			return fixtureMessageSaveRefused
		}
		return nil
	}
}

func TestMessageAllowPreparationFailureRetainsAnswer(t *testing.T) {
	f, client, operator := messagePermissionFixture(t)
	ctx := f.run.ctx
	a := f.run.f.a
	logs := &capturedLogs{}
	a.useLogs(logs)
	intent := messagePermissionIntent("other-agent", "direct-preflight-fails")
	first, err := client.WithContext(ctx).Request(intent)
	if err != nil || first.Outcome != askswire.PermissionOutcomePending || first.Answer == nil {
		t.Fatal(first, err)
	}
	id := first.Answer.ID
	restore := failMetaHolderRefresh(f, 1)
	if out, err := operator.AnswerPermissionIfPendingContext(ctx, id, "allow"); err != nil || out.Outcome != askswire.OperatorDecisionOutcomeAnswered {
		t.Fatal(out, err)
	}
	flight := waitAllowFlight(t, a, id)
	restore()
	if flight.outcome != allowWaiting && flight.outcome != allowSaved {
		t.Fatalf("completion %+v", flight)
	}
	if record, found, err := a.book.ApplicationRecord(id); err != nil || !found || record.Option != "allow" {
		t.Fatal("preparation failure changed the answer", record, found, err)
	}
	if len(logs.records) != 0 {
		t.Fatal("preparation failure wrote a release row", logs.records)
	}
	if flight := waitAllowFlight(t, a, id); flight.outcome != allowSaved {
		t.Fatalf("the kept Allow did not save on the next wake: %+v", flight)
	}
}

// The person allowed one app to message another and the save could not be
// evaluated: the Allow is kept, the app's requests read unavailable and ask
// nothing new, and the app's request after the store reads again saves it.
func TestMessageAllowNotSavedIsReleasedAndAskedAfresh(t *testing.T) {
	f, client, operator := messagePermissionFixture(t)
	ctx := f.run.ctx
	a := f.run.f.a
	logs := &capturedLogs{}
	a.useLogs(logs)
	intent := messagePermissionIntent("other-agent", "save-fails")
	first, err := client.WithContext(ctx).Request(intent)
	if err != nil || first.Outcome != askswire.PermissionOutcomePending || first.Answer == nil {
		t.Fatal(first, err)
	}
	policy := a.rights.policy
	refresh := policy.RefreshMetaHolder
	policy.RefreshMetaHolder = func(context.Context) error { return errors.New("messages: target preparation unavailable") }
	if out, err := operator.AnswerPermissionIfPendingContext(ctx, first.Answer.ID, "allow"); err != nil || out.Outcome != askswire.OperatorDecisionOutcomeAnswered {
		t.Fatal(out, err)
	}
	if flight := waitAllowFlight(t, a, first.Answer.ID); flight.outcome != allowWaiting {
		t.Fatalf("completion %+v", flight)
	}
	if _, found, err := a.book.ApplicationRecord(first.Answer.ID); err != nil || !found {
		t.Fatal("the waiting Allow was lost", found, err)
	}
	if again, err := client.WithContext(ctx).Request(intent); err == nil && again.Answer != nil && again.Answer.ID != first.Answer.ID {
		t.Fatal("a fresh question while the Allow waits", again)
	}
	if len(logs.records) != 0 {
		t.Fatal("a waiting Allow wrote a not-saved record", logs.records)
	}
	policy.RefreshMetaHolder = refresh
	if again, err := client.WithContext(ctx).Request(intent); err != nil || again.Outcome != askswire.PermissionOutcomeAnswered || again.Answer == nil || again.Answer.ID != first.Answer.ID {
		t.Fatal("the app's request did not complete the kept Allow", again, err)
	}
	if saved, err := policy.AppliedFirstUseAllow(first.Answer.ID); err != nil || !saved {
		t.Fatal("the kept Allow has no receipt after the app's request", saved, err)
	}
}

// A saved Allow whose later save attempt fails keeps its question: Rights'
// completion receipt, read under the Book lock, decides.
func TestSavedMessageAllowStaysWhenALaterSaveFails(t *testing.T) {
	f, client, operator := messagePermissionFixture(t)
	ctx := f.run.ctx
	a := f.run.f.a
	first, err := requestPastBudget(t, ctx, client, messagePermissionIntent("other-agent", "saved-then-fails"))
	if err != nil || first.Outcome != askswire.PermissionOutcomePending || first.Answer == nil {
		t.Fatal(first, err)
	}
	if out, err := operator.AnswerPermissionIfPendingContext(ctx, first.Answer.ID, "allow"); err != nil || out.Outcome != askswire.OperatorDecisionOutcomeAnswered {
		t.Fatal(out, err)
	}
	revision, _, err := a.rights.policy.SelectorSnapshotContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if edit, err := a.applyPermissionAllow(ctx, f.run.f.panel, revision, first.Answer.ID, func() error { return nil }); err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatal(edit, err)
	}
	revision, _, err = a.rights.policy.SelectorSnapshotContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	edit, err := a.applyPermissionAllow(ctx, f.run.f.panel, revision, first.Answer.ID, refusePinnedMessageSaveOnce())
	if edit.Outcome == rwire.PolicyEditOutcomeApplied || !errors.Is(err, fixtureMessageSaveRefused) {
		t.Fatal("the injected failure did not fail", edit)
	}
	if _, found, err := a.book.ApplicationRecord(first.Answer.ID); err != nil || !found {
		t.Fatal("a saved Allow was released", found, err)
	}
	if got := a.rights.policy.Decide(f.self, ActionApplicationMessage, "app:other-agent"); got.Outcome != rwire.DecisionOutcomePermitted {
		t.Fatal("the saved permission was lost", got)
	}
}

func TestMessageAllowReportFailureKeepsTheSavedAnswer(t *testing.T) {
	f, client, operator := messagePermissionFixture(t)
	ctx := f.run.ctx
	a := f.run.f.a
	first, err := requestPastBudget(t, ctx, client, messagePermissionIntent("other-agent", "direct-report-fails"))
	if err != nil || first.Outcome != askswire.PermissionOutcomePending || first.Answer == nil {
		t.Fatal(first, err)
	}
	id := first.Answer.ID
	if out, err := operator.AnswerPermissionIfPendingContext(ctx, id, "allow"); err != nil || out.Outcome != askswire.OperatorDecisionOutcomeAnswered {
		t.Fatal(out, err)
	}
	reportFailure := errors.New("fixture checked report stopped")
	var diagnostic atomic.Pointer[string]
	report := a.report
	defer func() { a.report = report }()
	a.report = func(err error) {
		if report != nil {
			report(err)
		}
		text := err.Error()
		if strings.Contains(text, "permission Allow "+id) {
			diagnostic.Store(&text)
		}
	}
	var reports atomic.Int64
	remove := a.rights.policy.OnChangeChecked(func() error {
		reports.Add(1)
		check, cancel := context.WithCancel(ctx)
		defer cancel()
		found, err := a.book.WithApplicationRecordContext(check, id, func(record asks.Record, _ string, _ []string) error {
			if record.Option != "allow" {
				return errors.New("fixture report lost the answer")
			}
			return nil
		})
		if err != nil || !found {
			t.Errorf("the report could not take the released Book pin: found %t, %v", found, err)
		}
		return reportFailure
	})
	defer remove()
	revision, _, err := a.rights.policy.SelectorSnapshotContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	authorize := func() error { return nil }
	edit, err := a.applyPermissionAllow(ctx, f.run.f.panel, revision, id, authorize)
	if edit.Outcome != rwire.PolicyEditOutcomeApplied || !errors.Is(err, reportFailure) || reports.Load() != 1 {
		t.Fatal("save with a failed report", edit, err, reports.Load())
	}
	got := diagnostic.Load()
	if got == nil {
		t.Fatal("applied save with a report failure did not produce a diagnostic")
	}
	if !strings.Contains(*got, "permission Allow "+id+": outcome="+edit.Outcome.String()) || strings.Contains(*got, "not saved") {
		t.Fatal("applied save diagnostic", *got)
	}
	if applied, err := a.rights.policy.AppliedFirstUseAllow(id); err != nil || !applied {
		t.Fatal("the report error changed the save receipt", applied, err)
	}
	if record, found, err := a.book.ApplicationRecord(id); err != nil || !found || record.Option != "allow" {
		t.Fatal("the report error changed the answer", record, found, err)
	}
	revision, _, err = a.rights.policy.SelectorSnapshotContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// The saved Allow is recognised by its receipt: Rights answers applied
	// at the current revision and writes nothing, so no change report, no
	// diagnostic and no Activity line follow.
	diagnostic.Store(nil)
	if edit, err := a.applyPermissionAllow(ctx, f.run.f.panel, revision, id, authorize); err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied || edit.Revision != revision || reports.Load() != 1 {
		t.Fatal("receipt reconciliation repeated the save", edit, err, reports.Load())
	}
	if got := diagnostic.Load(); got != nil {
		t.Fatal("the recognised Allow reported again", *got)
	}
	if after, _, err := a.rights.policy.SelectorSnapshotContext(ctx); err != nil || after != revision {
		t.Fatal("the recognised Allow wrote the policy", after, revision, err)
	}
}

// The typed save releases only a record it attempted to save. A first-use
// question answered Allow belongs to the legacy save, and stays.
func TestTypedSaveKeepsARecordItNeverSaves(t *testing.T) {
	f, _, _ := messagePermissionFixture(t)
	a := f.run.f.a
	record, _, err := a.book.AskApplication(a.scope, a.display, "legacy-first-use", asks.FirstUseKey,
		map[string]string{"program": f.selfProgram, "action": "abstraction.model/lookup", "resource": "hf"}, listen.Seen{})
	if err != nil {
		t.Fatal(err)
	}
	if _, outcome, err := a.book.AnswerApplicationIfPendingAuthorized(record.ID, "allow", nil); err != nil || outcome != "answered" {
		t.Fatal(outcome, err)
	}
	revision, _, err := a.rights.policy.SelectorSnapshotContext(f.run.ctx)
	if err != nil {
		t.Fatal(err)
	}
	edit, err := a.applyPermissionAllow(f.run.ctx, f.run.f.panel, revision, record.ID, func() error { return nil })
	if err != nil || edit.Outcome != rwire.PolicyEditOutcomeInvalid {
		t.Fatal(edit, err)
	}
	if _, found, err := a.book.ApplicationRecord(record.ID); err != nil || !found {
		t.Fatal("the typed save released a record it never saves", found, err)
	}
}
