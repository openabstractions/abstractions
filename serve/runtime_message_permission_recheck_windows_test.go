//go:build windows

package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	askswire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	asksservice "github.com/openabstractions/abstraction-asks/go/application"
	cas "github.com/openabstractions/abstraction-cas/go"
	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstraction-facade/go/grants"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// The person allowed Claude to message OpenCode, but the Panel's separate
// rule commit never landed (owner R10, 2026-11-08). The agent's same-key
// recheck must save that recorded Allow, and the next Prepare must succeed.
func TestMessagePermissionRecheckSavesRecordedAllow(t *testing.T) {
	const receiver = "oa-opencode-integration"
	f, client, operator := messagePermissionFixtureFor(t, messagesObserveFixtureNamed(t, receiver, receiver+".exe", true), "recheck")
	ctx := f.run.ctx
	self := messages1608Presence(t, f.run, f.reader.call, "", "source")
	pin, err := f.other.call.RetainProcess()
	if err != nil {
		t.Fatal(err)
	}
	_, otherSubject, session, _, err := nativeInboxPeer(pin, time.Now())
	pin.Close()
	if err != nil {
		t.Fatal(err)
	}
	presence := f.run.d.announceInSession(ctx, otherSubject, session, fwire.ApplicationPresence{Application: receiver, LeaseMs: 60000, Contexts: []fwire.ApplicationContext{{Name: "opencode-chat"}}})
	if presence.Outcome != fwire.ApplicationOutcomeApplied {
		t.Fatal(presence)
	}
	for _, row := range []struct {
		r                 *messagesReceiver
		instance, context string
	}{{f.reader, self, "source"}, {f.other, presence.Instance, "opencode-chat"}} {
		if out, err := row.r.InboxOpen(row.instance, row.context, ""); err != nil || out.Outcome != msg.OutcomeOpened {
			t.Fatal(out, err)
		}
	}
	prepare := func() msg.PrepareResult {
		t.Helper()
		out, err := f.reader.Prepare(self, "source", msg.PrepareRequest{Receiver: "app:" + receiver, Context: "opencode-chat", Kind: new(msg.KindNote), Body: "hello"})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	if out := prepare(); out.Outcome != msg.OutcomeForbidden || out.Reason != "access:"+receiver {
		t.Fatal("first prepare", out)
	}
	intent := messagePermissionIntent(receiver, "person-allowed")
	first, err := client.RequestContext(ctx, intent)
	if err != nil || first.Outcome != askswire.PermissionOutcomePending || first.Answer == nil {
		t.Fatal(first, err)
	}
	// The answer is recorded; its rule commit is lost, as on the owner's install.
	if out, err := operator.AnswerPermissionIfPendingContext(ctx, first.Answer.ID, "allow"); err != nil || out.Outcome != askswire.OperatorDecisionOutcomeAnswered {
		t.Fatal(out, err)
	}
	if out := prepare(); out.Outcome != msg.OutcomeForbidden {
		t.Fatal("recorded Allow alone authorized Prepare", out)
	}
	recheck, err := client.RequestContext(ctx, intent)
	if err != nil || recheck.Outcome != askswire.PermissionOutcomeAnswered || recheck.Answer == nil || recheck.Answer.ID != first.Answer.ID || recheck.Answer.Option != "allow" {
		t.Fatal("same-key recheck lost the answer", recheck, err)
	}
	if observed, err := client.ObserveQuestionContext(ctx, first.Answer.ID, 0); err != nil || observed.Observation.Outcome != askswire.PermissionOutcomePermitted {
		t.Fatal("recheck did not save the recorded Allow", observed, err)
	}
	// The saved rule records the person's Allow as its consent; Undo below
	// removes only rules carrying this decision ID.
	if applied, err := f.run.f.a.rights.policy.AppliedFirstUseAllow(first.Answer.ID); err != nil || !applied {
		t.Fatal("saved rule does not record the person's Allow", applied, err)
	}
	if pending, err := f.run.f.a.book.PendingTypedPermissions(); err != nil || len(pending) != 0 {
		t.Fatal("recheck asked the person again", pending, err)
	}
	if out := prepare(); out.Outcome != msg.OutcomePage || out.SendRequest == nil || out.SendRequest.To != "app:"+receiver {
		t.Fatal("prepare after saved Allow", out)
	}
	// A fresh key reads the saved permission directly.
	if fresh, err := client.RequestContext(ctx, messagePermissionIntent(receiver, "fresh-key")); err != nil || fresh.Outcome != askswire.PermissionOutcomePermitted {
		t.Fatal(fresh, err)
	}
	// Undo keeps the completion receipt: a later recheck never re-applies it.
	a := f.run.f.a
	revision, _, err := a.rights.policy.SelectorSnapshotContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	undo, err := a.undoPermissionEffect(ctx, f.run.f.panel, revision, first.Answer.ID, func() error { return nil })
	if err != nil || undo.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatal(undo, err)
	}
	if _, err := client.RequestContext(ctx, intent); err != nil {
		t.Fatal(err)
	}
	if out := prepare(); out.Outcome != msg.OutcomeForbidden {
		t.Fatal("recheck re-granted an undone Allow", out)
	}
}

// A recorded Allow naming two receivers is saved whole on the recheck; its
// Undo removes both pairs, and a later recheck never applies it again.
func TestMessagePermissionRecheckSavesEveryRecordedPair(t *testing.T) {
	f, client, operator := messagePermissionFixture(t)
	ctx := f.run.ctx
	a := f.run.f.a
	enrollExtraMessageAgent(t, f, "second-agent")
	intent := messagePermissionIntent("other-agent", "recheck-both")
	first, err := client.RequestContext(ctx, intent)
	if err != nil || first.Outcome != askswire.PermissionOutcomePending || first.Answer == nil {
		t.Fatal(first, err)
	}
	pending, err := a.book.PendingTypedPermissions()
	if err != nil || len(pending) != 1 || len(pending[0].TypedPermission.Effect.Selections) != 2 {
		t.Fatal("the question does not name both receivers", pending, err)
	}
	subject := pending[0].TypedPermission.Effect.Subject
	if out, err := operator.AnswerPermissionIfPendingContext(ctx, first.Answer.ID, "allow"); err != nil || out.Outcome != askswire.OperatorDecisionOutcomeAnswered {
		t.Fatal(out, err)
	}
	allowed := func(name string) bool {
		return a.rights.decide(ctx, subject, grants.ApplicationMessageAction, "app:"+name).Outcome == rwire.DecisionOutcomePermitted
	}
	if allowed("other-agent") || allowed("second-agent") {
		t.Fatal("the recorded answer alone wrote a rule")
	}
	recheck, err := client.RequestContext(ctx, intent)
	if err != nil || recheck.Answer == nil || recheck.Answer.ID != first.Answer.ID {
		t.Fatal(recheck, err)
	}
	if !allowed("other-agent") || !allowed("second-agent") {
		t.Fatal("the recheck did not save every recorded pair")
	}
	revision, _, err := a.rights.policy.SelectorSnapshotContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if undo, err := a.undoPermissionEffect(ctx, f.run.f.panel, revision, first.Answer.ID, func() error { return nil }); err != nil || undo.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatal(undo, err)
	}
	if _, err := client.RequestContext(ctx, intent); err != nil {
		t.Fatal(err)
	}
	if allowed("other-agent") || allowed("second-agent") {
		t.Fatal("a recheck re-applied an undone Allow")
	}
}

// Architect ruling A: only the latest decision for an exact pair is written.
// A later Don't allow for the same pair wins over an earlier unsaved Allow.
func TestMessagePermissionLaterDontAllowWinsOverUnsavedAllow(t *testing.T) {
	f, client, operator := messagePermissionFixture(t)
	ctx := f.run.ctx
	a := f.run.f.a
	intent := messagePermissionIntent("other-agent", "earlier-allow")
	first, err := client.RequestContext(ctx, intent)
	if err != nil || first.Outcome != askswire.PermissionOutcomePending || first.Answer == nil {
		t.Fatal(first, err)
	}
	if out, err := operator.AnswerPermissionIfPendingContext(ctx, first.Answer.ID, "allow"); err != nil || out.Outcome != askswire.OperatorDecisionOutcomeAnswered {
		t.Fatal(out, err)
	}
	record, found, err := a.book.ApplicationRecord(first.Answer.ID)
	if err != nil || !found {
		t.Fatal(found, err)
	}
	subject := record.TypedPermission.Effect.Subject
	// A later question for the same pair, answered Don't allow.
	later, outcome, err := a.book.AskTypedPermissionAuthorizedFrom(asksservice.PermissionScope(subject.Account, subject.Program), "later", "later-decision", *record.TypedPermission, record.Via, asks.Publisher{}, nil)
	if err != nil || outcome != "pending" {
		t.Fatal(outcome, err)
	}
	if out, err := operator.AnswerPermissionIfPendingContext(ctx, later.ID, "refuse"); err != nil || out.Outcome != askswire.OperatorDecisionOutcomeAnswered {
		t.Fatal(out, err)
	}
	if _, err := client.RequestContext(ctx, intent); err != nil {
		t.Fatal(err)
	}
	if a.rights.decide(ctx, subject, grants.ApplicationMessageAction, "app:other-agent").Outcome == rwire.DecisionOutcomePermitted {
		t.Fatal("an earlier Allow overrode the later Don't allow")
	}
	if applied, err := a.rights.policy.AppliedFirstUseAllow(first.Answer.ID); err != nil || applied {
		t.Fatal("earlier Allow was completed", applied, err)
	}
}

func TestMessagePermissionRecheckKeepsAllowOnPreflightFailure(t *testing.T) {
	f, client, operator := messagePermissionFixture(t)
	ctx := f.run.ctx
	a := f.run.f.a
	intent := messagePermissionIntent("other-agent", "failing-save")
	first, err := client.RequestContext(ctx, intent)
	if err != nil || first.Outcome != askswire.PermissionOutcomePending || first.Answer == nil {
		t.Fatal(first, err)
	}
	if out, err := operator.AnswerPermissionIfPendingContext(ctx, first.Answer.ID, "allow"); err != nil || out.Outcome != askswire.OperatorDecisionOutcomeAnswered {
		t.Fatal(out, err)
	}
	// The native save's metadata refresh runs before the deferred edit.
	refresh := a.rights.policy.RefreshMetaHolder
	var calls atomic.Int64
	a.rights.policy.RefreshMetaHolder = func(ctx context.Context) error {
		if calls.Add(1) == 2 {
			return errors.New("fixture metadata unavailable")
		}
		return refresh(ctx)
	}
	failed, err := client.RequestContext(ctx, intent)
	a.rights.policy.RefreshMetaHolder = refresh
	if err != nil || failed.Outcome != askswire.PermissionOutcomeUnavailable || failed.Answer != nil {
		t.Fatal("recheck with unavailable preparation", failed, err)
	}
	if record, found, err := a.book.ApplicationRecord(first.Answer.ID); err != nil || !found || record.Option != "allow" {
		t.Fatal("preflight failure changed the recorded Allow", record, found, err)
	}
	if applied, err := a.rights.policy.AppliedFirstUseAllow(first.Answer.ID); err != nil || applied {
		t.Fatal("preflight failure wrote a receipt", applied, err)
	}
	again, err := client.RequestContext(ctx, intent)
	if err != nil || again.Outcome != askswire.PermissionOutcomeAnswered || again.Answer == nil || again.Answer.ID != first.Answer.ID {
		t.Fatal("recheck after preparation recovered", again, err)
	}
	if applied, err := a.rights.policy.AppliedFirstUseAllow(first.Answer.ID); err != nil || !applied {
		t.Fatal("recovered recheck did not save its receipt", applied, err)
	}
}

func TestMessagePermissionRecheckReportFailureKeepsTheSavedAllow(t *testing.T) {
	f, client, operator := messagePermissionFixture(t)
	ctx := f.run.ctx
	a := f.run.f.a
	reportFailure := errors.New("fixture checked Request report failed")
	var diagnostic atomic.Pointer[string]
	var diagnosticCount atomic.Int64
	report := a.report
	a.report = func(err error) {
		if report != nil {
			report(err)
		}
		message := err.Error()
		if strings.Contains(message, reportFailure.Error()) {
			diagnostic.Store(&message)
			diagnosticCount.Add(1)
		}
	}
	intent := messagePermissionIntent("other-agent", "recheck-report")
	first, err := client.RequestContext(ctx, intent)
	if err != nil || first.Outcome != askswire.PermissionOutcomePending || first.Answer == nil {
		t.Fatal(first, err)
	}
	id := first.Answer.ID
	if out, err := operator.AnswerPermissionIfPendingContext(ctx, id, "allow"); err != nil || out.Outcome != askswire.OperatorDecisionOutcomeAnswered {
		t.Fatal(out, err)
	}
	var reports atomic.Int64
	remove := a.rights.policy.OnChangeChecked(func() error {
		reports.Add(1)
		check, cancel := context.WithCancel(ctx)
		defer cancel()
		found, err := a.book.WithApplicationRecordContext(check, id, func(record asks.Record, _ string, _ []string) error {
			if record.Option != "allow" {
				return errors.New("fixture report lost the Allow")
			}
			return nil
		})
		if err != nil || !found {
			t.Errorf("the report could not take the released Book pin: found %t, %v", found, err)
		}
		return reportFailure
	})
	defer remove()
	result, err := client.RequestContext(ctx, intent)
	if err != nil || result.Outcome != askswire.PermissionOutcomeUnavailable || reports.Load() != 1 {
		t.Fatal("recheck after a failed report", result, err, reports.Load())
	}
	want := "asks: typed permission: recorded message Allow " + id + " on recheck: outcome=" + rwire.PolicyEditOutcomeApplied.String() + ": " + reportFailure.Error()
	if got := diagnostic.Load(); got == nil {
		t.Fatal("an applied Request with a failed report produced no diagnostic")
	} else if *got != want || diagnosticCount.Load() != 1 {
		t.Fatalf("expected one applied report diagnostic %q, got %q (%d)", want, *got, diagnosticCount.Load())
	}
	if applied, err := a.rights.policy.AppliedFirstUseAllow(id); err != nil || !applied {
		t.Fatal("the report failure changed the save receipt", applied, err)
	}
	if record, found, err := a.book.ApplicationRecord(id); err != nil || !found || record.Option != "allow" {
		t.Fatal("the report failure changed the recorded Allow", record, found, err)
	}
	if observed, err := client.ObserveQuestionContext(ctx, id, 0); err != nil || observed.Observation.Outcome != askswire.PermissionOutcomePermitted {
		t.Fatal("the report failure changed the saved permission", observed, err)
	}
	if again, err := client.RequestContext(ctx, intent); err != nil || again.Outcome != askswire.PermissionOutcomeAnswered || reports.Load() != 1 {
		t.Fatal("recheck did not retain the existing save", again, err, reports.Load())
	}
}

func TestMessagePermissionRecheckRetriesOldFactsOnce(t *testing.T) {
	f, client, operator := messagePermissionFixture(t)
	ctx := f.run.ctx
	a, directory := f.run.f.a, f.run.d
	intent := messagePermissionIntent("other-agent", "recheck-old-facts")
	first, err := client.RequestContext(ctx, intent)
	if err != nil || first.Outcome != askswire.PermissionOutcomePending || first.Answer == nil {
		t.Fatal(first, err)
	}
	if out, err := operator.AnswerPermissionIfPendingContext(ctx, first.Answer.ID, "allow"); err != nil || out.Outcome != askswire.OperatorDecisionOutcomeAnswered {
		t.Fatal(out, err)
	}
	refresh, readImage := a.rights.policy.RefreshMetaHolder, directory.agentImage
	defer func() { a.rights.policy.RefreshMetaHolder, directory.agentImage = refresh, readImage }()
	read := readImage
	if read == nil {
		read = readApplicationAgentImage
	}
	var prepared atomic.Int64
	var aged atomic.Bool
	a.rights.policy.RefreshMetaHolder = func(ctx context.Context) error {
		if err := refresh(ctx); err != nil {
			return err
		}
		prepared.Add(1)
		return nil
	}
	directory.agentImage = func(ctx context.Context, program, binding string) (applicationAgentImage, error) {
		image, err := read(ctx, program, binding)
		if err != nil || program != f.otherProgram || prepared.Load() != 2 || !aged.CompareAndSwap(false, true) {
			return image, err
		}
		// Age only the saved input snapshot after the receiver proof. The
		// real permit guard still reads the original fixture file.
		roles := directory.roles.Load()
		if roles == nil || roles.messaging == nil || len(roles.messaging.inputs) == 0 {
			return image, errors.New("fixture lost its prepared messaging facts")
		}
		updated := *roles
		facts := *roles.messaging
		facts.inputs = slices.Clone(facts.inputs)
		facts.inputs[0].raw = append(slices.Clone(facts.inputs[0].raw), '\n')
		updated.messaging = &facts
		directory.roles.Store(&updated)
		return image, nil
	}
	var reports atomic.Int64
	remove := a.rights.policy.OnChangeChecked(func() error { reports.Add(1); return nil })
	defer remove()
	result, err := client.RequestContext(ctx, intent)
	if err != nil || result.Outcome != askswire.PermissionOutcomeAnswered || result.Answer == nil || result.Answer.ID != first.Answer.ID || !aged.Load() || prepared.Load() != 3 || reports.Load() != 1 {
		t.Fatal("recheck did not refresh once and save once", result, err, aged.Load(), prepared.Load(), reports.Load())
	}
	if applied, err := a.rights.policy.AppliedFirstUseAllow(first.Answer.ID); err != nil || !applied {
		t.Fatal("the retry lost its original receipt", applied, err)
	}
}

func TestMessagePermissionRecheckReleasesOnlyWithReadableReceipts(t *testing.T) {
	const receiverClass = "messages: current receiver unavailable"
	for _, test := range []struct {
		name       string
		unreadable bool
	}{
		{"readable", false},
		{"unreadable", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			f, client, operator := messagePermissionFixture(t)
			ctx, cancel := testWaitContext(t, f.run.ctx)
			defer cancel()
			a, directory := f.run.f.a, f.run.d
			policy, path := a.rights.policy, a.rights.path
			intent := messagePermissionIntent("other-agent", "recheck-receipt")
			first, err := client.RequestContext(ctx, intent)
			if err != nil || first.Outcome != askswire.PermissionOutcomePending || first.Answer == nil {
				t.Fatal(first, err)
			}
			id := first.Answer.ID
			if out, err := operator.AnswerPermissionIfPendingContext(ctx, id, "allow"); err != nil || out.Outcome != askswire.OperatorDecisionOutcomeAnswered {
				t.Fatal(out, err)
			}
			original, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var faulted atomic.Bool
			restoreState := func() {
				if faulted.Load() {
					if err := os.WriteFile(path, original, 0o600); err != nil {
						t.Error(err)
						return
					}
					faulted.Store(false)
					if err := policy.CheckState(context.WithoutCancel(ctx)); err != nil {
						t.Error("the restored policy is not read", err)
					}
				}
			}
			t.Cleanup(restoreState)

			refresh, readImage := policy.RefreshMetaHolder, directory.agentImage
			defer func() { policy.RefreshMetaHolder, directory.agentImage = refresh, readImage }()
			var prepares, reports atomic.Int64
			var injected atomic.Bool
			policy.RefreshMetaHolder = func(ctx context.Context) error {
				if err := refresh(ctx); err != nil {
					return err
				}
				prepares.Add(1)
				return nil
			}
			read := readImage
			if read == nil {
				read = readApplicationAgentImage
			}
			directory.agentImage = func(ctx context.Context, program, binding string) (applicationAgentImage, error) {
				image, err := read(ctx, program, binding)
				if err != nil || program != f.otherProgram || prepares.Load() != 2 || !injected.CompareAndSwap(false, true) {
					return image, err
				}
				// Make the pinned edit's bounded read fail after the real
				// receiver proof, without changing its registration file.
				roles := directory.roles.Load()
				if roles == nil || roles.messaging == nil || len(roles.messaging.inputs) < 2 || len(roles.messaging.inputs[1].raw) < 2 {
					return image, errors.New("fixture has no bounded receiver input")
				}
				updated, facts := *roles, *roles.messaging
				facts.inputs = slices.Clone(facts.inputs)
				facts.inputs[1].limit = 1
				updated.messaging = &facts
				directory.roles.Store(&updated)
				return image, nil
			}
			remove := policy.OnChangeChecked(func() error { reports.Add(1); return nil })
			defer remove()
			logs := &capturedLogs{}
			a.useLogs(logs)
			const invalidState = "{"
			var diagnosed atomic.Bool
			diagnostic := make(chan error, 1)
			want := "asks: typed permission: recorded message Allow " + id + " not saved on recheck: outcome=unavailable: " + receiverClass
			report := a.report
			a.report = func(err error) {
				if report != nil {
					report(err)
				}
				if err.Error() != want || !diagnosed.CompareAndSwap(false, true) {
					return
				}
				// The save has returned from its Book pin. Fault only the
				// following read of the fixture's receipts during release.
				current, failure := os.ReadFile(path)
				if failure == nil && !bytes.Equal(current, original) {
					failure = errors.New("fixture decision file changed before release")
				}
				if failure == nil && test.unreadable {
					faulted.Store(true)
					failure = os.WriteFile(path, []byte(invalidState), 0o600)
					// The notice of this change can come later than the
					// release's read; CheckState reads the file now.
					if failure == nil && policy.CheckState(ctx) == nil {
						failure = errors.New("the damaged decision file still reads")
					}
				}
				diagnostic <- failure
			}

			recheck, err := client.RequestContext(ctx, intent)
			if err != nil || !injected.Load() || prepares.Load() != 2 || reports.Load() != 0 {
				t.Fatal(recheck, err, injected.Load(), prepares.Load(), reports.Load())
			}
			select {
			case err := <-diagnostic:
				if err != nil {
					t.Fatal(err)
				}
			default:
				t.Fatal("Request did not reach the terminal receiver admission refusal")
			}
			record, found, err := a.book.ApplicationRecord(id)
			if err != nil {
				t.Fatal(err)
			}
			logs.mu.Lock()
			rows := slices.Clone(logs.records)
			logs.mu.Unlock()
			if test.unreadable {
				if recheck.Outcome != askswire.PermissionOutcomeUnavailable || recheck.Answer != nil || !found || record.Option != "allow" || len(rows) != 0 {
					t.Fatal("unreadable receipt released the Allow", recheck, found, record.Option, rows)
				}
				if current, err := os.ReadFile(path); err != nil || string(current) != invalidState {
					t.Fatal("release replaced the unreadable receipt state", err)
				}
				if saved, err := policy.AppliedPermissionEffect(id); err == nil || saved {
					t.Fatal("the fixture receipt remained readable", saved, err)
				}
				restoreState()
			} else {
				if recheck.Outcome != askswire.PermissionOutcomePending || recheck.Answer == nil || recheck.Answer.ID == id || found {
					t.Fatal("proved-unsaved Allow did not ask afresh", recheck, found)
				}
				if len(rows) != 1 || rows[0].Attrs["question.id"] != id || rows[0].Attrs["question.outcome"] != "not_applied" || rows[0].Attrs["permission.error"] != receiverClass {
					t.Fatal("proved-unsaved release did not record its actual reason", rows)
				}
			}

			if current, err := os.ReadFile(path); err != nil || !bytes.Equal(current, original) {
				t.Fatal("terminal refusal changed the original policy", err)
			}
			if saved, err := policy.AppliedFirstUseAllow(id); err != nil || saved {
				t.Fatal("terminal refusal wrote a legacy receipt", saved, err)
			}
			if saved, err := policy.AppliedPermissionEffect(id); err != nil || saved {
				t.Fatal("terminal refusal wrote a typed receipt", saved, err)
			}
			if test.unreadable {
				again, err := client.RequestContext(ctx, intent)
				if err != nil || again.Outcome != askswire.PermissionOutcomeAnswered || again.Answer == nil || again.Answer.ID != id || reports.Load() != 1 {
					t.Fatal("readable state did not recover the original Allow", again, err, reports.Load())
				}
				if saved, err := policy.AppliedFirstUseAllow(id); err != nil || !saved {
					t.Fatal("recovered Request did not save its original receipt", saved, err)
				}
			}
		})
	}
}

func TestMessagePermissionSaveReceiverAdmission(t *testing.T) {
	const receiverClass = "messages: current receiver unavailable"
	for _, tc := range []struct {
		name, class          string
		preparations         int64
		stale, provedUnsaved bool
	}{
		{"stale", receiverClass, 2, true, true},
		{"read-error", receiverClass, 1, false, true},
		{"missing-program", receiverClass, 1, false, true},
		{"identity-unavailable", "messages: native consent party unavailable", 1, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, client, operator := messagePermissionFixture(t)
			a, directory := f.run.f.a, f.run.d
			policy := a.rights.policy
			intent := messagePermissionIntent("other-agent", "receiver-admission")
			first, err := client.RequestContext(f.run.ctx, intent)
			if err != nil || first.Outcome != askswire.PermissionOutcomePending || first.Answer == nil {
				t.Fatal(first, err)
			}
			id := first.Answer.ID
			if out, err := operator.AnswerPermissionIfPendingContext(f.run.ctx, id, "allow"); err != nil || out.Outcome != askswire.OperatorDecisionOutcomeAnswered {
				t.Fatal(out, err)
			}
			revision, _, err := policy.SelectorSnapshotContext(f.run.ctx)
			if err != nil {
				t.Fatal(err)
			}

			// The caller budget is one second below the five-second holder
			// preparation cap and 3.5 seconds above the 500 ms decision floor.
			// Both attempts must use the original deadline.
			const receiverAdmissionBudget = 4 * time.Second
			ctx, cancel := context.WithTimeout(f.run.ctx, receiverAdmissionBudget)
			defer cancel()
			deadline, _ := ctx.Deadline()
			refresh, readImage := policy.RefreshMetaHolder, directory.agentImage
			defer func() { policy.RefreshMetaHolder, directory.agentImage = refresh, readImage }()
			var preparations, reports atomic.Int64
			var changedDeadline atomic.Bool
			policy.RefreshMetaHolder = func(ctx context.Context) error {
				if got, ok := ctx.Deadline(); !ok || !got.Equal(deadline) {
					changedDeadline.Store(true)
				}
				if err := refresh(ctx); err != nil {
					return err
				}
				preparations.Add(1)
				return nil
			}
			read := readImage
			if read == nil {
				read = readApplicationAgentImage
			}
			directory.agentImage = func(ctx context.Context, program, binding string) (applicationAgentImage, error) {
				image, err := read(ctx, program, binding)
				if err != nil || program != f.otherProgram || preparations.Load() == 0 {
					return image, err
				}
				if tc.name == "identity-unavailable" {
					return image, errors.New("fixture receiver identity unavailable")
				}
				// Keep the fixture files and verified receiver unchanged. The
				// permit callback reads these facts through its normal path.
				roles := directory.roles.Load()
				if roles == nil || roles.messaging == nil || len(roles.messaging.inputs) < 2 || len(roles.messaging.inputs[1].raw) < 2 {
					return image, errors.New("fixture receiver facts unavailable")
				}
				updated, facts := *roles, *roles.messaging
				switch tc.name {
				case "stale":
					facts.inputs = slices.Clone(facts.inputs)
					facts.inputs[1].raw = append(slices.Clone(facts.inputs[1].raw), '\n')
				case "read-error":
					facts.inputs = slices.Clone(facts.inputs)
					facts.inputs[1].limit = 1
				case "missing-program":
					facts.agents = slices.Clone(facts.agents)
					for i := range facts.agents {
						if facts.agents[i].name == "other-agent" {
							facts.agents[i].program = ""
						}
					}
				}
				updated.messaging = &facts
				directory.roles.Store(&updated)
				return image, nil
			}
			remove := policy.OnChangeChecked(func() error { reports.Add(1); return nil })
			defer remove()
			edit, provedUnsaved, directMessage, err := a.savePermissionEffectFor(ctx, f.run.f.panel, revision, id, func() error { return nil }, false, true)
			if !directMessage || edit.Outcome != rwire.PolicyEditOutcomeUnavailable || provedUnsaved != tc.provedUnsaved || grants.PermissionErrorClass(err) != tc.class || errors.Is(err, errOldMessageFacts) != tc.stale {
				t.Fatal(edit, provedUnsaved, err)
			}
			if tc.class == receiverClass {
				want := receiverClass
				if tc.stale {
					want += ": asks: messaging facts changed"
				}
				if err == nil || err.Error() != want {
					t.Fatalf("receiver diagnostic = %v, want %q", err, want)
				}
			}
			if preparations.Load() != tc.preparations || changedDeadline.Load() || reports.Load() != 0 {
				t.Fatal("preparations, changed deadline, reports", preparations.Load(), changedDeadline.Load(), reports.Load())
			}
			if got, _, err := policy.SelectorSnapshotContext(f.run.ctx); err != nil || got != revision {
				t.Fatal("failed save changed the policy revision", got, err)
			}
			if applied, err := policy.AppliedFirstUseAllow(id); err != nil || applied {
				t.Fatal("failed save wrote a legacy receipt", applied, err)
			}
			if applied, err := policy.AppliedPermissionEffect(id); err != nil || applied {
				t.Fatal("failed save wrote a typed receipt", applied, err)
			}
			if record, found, err := a.book.ApplicationRecord(id); err != nil || !found || record.Option != "allow" {
				t.Fatal("save changed the retained answer", found, err)
			}
		})
	}
}

// Architect review of b17570889: a later Allow for the same pair that was
// saved and then removed is the latest decision; the earlier unsaved Allow
// is never written by a recheck.
func TestMessagePermissionRemovedLaterAllowWinsOverUnsavedAllow(t *testing.T) {
	f, client, operator := messagePermissionFixture(t)
	ctx := f.run.ctx
	a := f.run.f.a
	intent := messagePermissionIntent("other-agent", "unsaved-allow")
	first, err := client.RequestContext(ctx, intent)
	if err != nil || first.Outcome != askswire.PermissionOutcomePending || first.Answer == nil {
		t.Fatal(first, err)
	}
	if out, err := operator.AnswerPermissionIfPendingContext(ctx, first.Answer.ID, "allow"); err != nil || out.Outcome != askswire.OperatorDecisionOutcomeAnswered {
		t.Fatal(out, err)
	}
	record, found, err := a.book.ApplicationRecord(first.Answer.ID)
	if err != nil || !found {
		t.Fatal(found, err)
	}
	subject := record.TypedPermission.Effect.Subject
	later, outcome, err := a.book.AskTypedPermissionAuthorizedFrom(asksservice.PermissionScope(subject.Account, subject.Program), "later", "later-allow", *record.TypedPermission, record.Via, asks.Publisher{}, nil)
	if err != nil || outcome != "pending" {
		t.Fatal(outcome, err)
	}
	if out, err := operator.AnswerPermissionIfPendingContext(ctx, later.ID, "allow"); err != nil || out.Outcome != askswire.OperatorDecisionOutcomeAnswered {
		t.Fatal(out, err)
	}
	revision, _, err := a.rights.policy.SelectorSnapshotContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	saved, err := a.applyPermissionAllow(ctx, f.run.f.panel, revision, later.ID, func() error { return nil })
	if err != nil || saved.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatal(saved, err)
	}
	removed, err := a.undoPermissionEffect(ctx, f.run.f.panel, saved.Revision, later.ID, func() error { return nil })
	if err != nil || removed.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatal(removed, err)
	}
	if _, err := client.RequestContext(ctx, intent); err != nil {
		t.Fatal(err)
	}
	if a.rights.decide(ctx, subject, grants.ApplicationMessageAction, "app:other-agent").Outcome == rwire.DecisionOutcomePermitted {
		t.Fatal("an earlier unsaved Allow was re-granted after a later Remove")
	}
}

// A recheck whose caller set no deadline saves the person's Allow when the
// policy file is held longer than one decision's budget, once it is free.
func TestMessagePermissionRecheckSavesAfterAHeldPolicyFile(t *testing.T) {
	f, client, operator := messagePermissionFixture(t)
	ctx := f.run.ctx
	a, directory := f.run.f.a, f.run.d
	intent := messagePermissionIntent("other-agent", "recheck-held-file")
	first, err := client.RequestContext(ctx, intent)
	if err != nil || first.Outcome != askswire.PermissionOutcomePending || first.Answer == nil {
		t.Fatal(first, err)
	}
	if out, err := operator.AnswerPermissionIfPendingContext(ctx, first.Answer.ID, "allow"); err != nil || out.Outcome != askswire.OperatorDecisionOutcomeAnswered {
		t.Fatal(out, err)
	}
	if applied, err := a.rights.policy.AppliedFirstUseAllow(first.Answer.ID); err != nil || applied {
		t.Fatal("the Allow was saved before the recheck", applied, err)
	}
	readImage := directory.agentImage
	defer func() { directory.agentImage = readImage }()
	read := readImage
	if read == nil {
		read = readApplicationAgentImage
	}
	var held atomic.Bool
	released := make(chan struct{})
	directory.agentImage = func(c context.Context, program, binding string) (applicationAgentImage, error) {
		image, err := read(c, program, binding)
		if err != nil || program != f.otherProgram || !held.CompareAndSwap(false, true) {
			return image, err
		}
		// The policy file is held for longer than one decision's budget
		// while the recheck saves.
		unlock, err := cas.LockContext(ctx, a.rights.path, false)
		if err != nil {
			return image, err
		}
		time.AfterFunc(heldPastDecisions, func() { unlock(); close(released) })
		return image, nil
	}
	var reports atomic.Int64
	remove := a.rights.policy.OnChangeChecked(func() error { reports.Add(1); return nil })
	defer remove()
	result, err := client.RequestContext(ctx, intent)
	if !held.Load() {
		t.Fatal("the recheck never read the receiver's image")
	}
	<-released
	if err != nil || result.Outcome != askswire.PermissionOutcomeAnswered || result.Answer == nil || result.Answer.ID != first.Answer.ID || reports.Load() != 1 {
		t.Fatal("the Allow was not saved once after the held policy file", result, err, reports.Load())
	}
	if applied, err := a.rights.policy.AppliedFirstUseAllow(first.Answer.ID); err != nil || !applied {
		t.Fatal("the Allow has no receipt", applied, err)
	}
}

// An undated recheck waiting for a held policy file ends when its call
// ends, and leaves the Book free. A dated save of the same Allow answers
// within its caller's time.
func TestMessagePermissionHeldPolicyFileEndsWithTheCall(t *testing.T) {
	f, client, operator := messagePermissionFixture(t)
	ctx := f.run.ctx
	a, directory := f.run.f.a, f.run.d
	intent := messagePermissionIntent("other-agent", "recheck-held-to-stop")
	first, err := client.RequestContext(ctx, intent)
	if err != nil || first.Outcome != askswire.PermissionOutcomePending || first.Answer == nil {
		t.Fatal(first, err)
	}
	id := first.Answer.ID
	if out, err := operator.AnswerPermissionIfPendingContext(ctx, id, "allow"); err != nil || out.Outcome != askswire.OperatorDecisionOutcomeAnswered {
		t.Fatal(out, err)
	}
	readImage := directory.agentImage
	defer func() { directory.agentImage = readImage }()
	read := readImage
	if read == nil {
		read = readApplicationAgentImage
	}
	var held atomic.Bool
	locked := make(chan func(), 1)
	directory.agentImage = func(c context.Context, program, binding string) (applicationAgentImage, error) {
		image, err := read(c, program, binding)
		if err != nil || program != f.otherProgram || !held.CompareAndSwap(false, true) {
			return image, err
		}
		unlock, err := cas.LockContext(ctx, a.rights.path, false)
		if err != nil {
			return image, err
		}
		locked <- unlock
		return image, nil
	}
	call, end := context.WithCancel(ctx)
	answered := make(chan error, 1)
	go func() {
		_, err := client.RequestContext(call, intent)
		answered <- err
	}()
	var unlock func()
	select {
	case unlock = <-locked:
	case <-testWait(t):
		t.Fatal("the recheck never reached its save")
	}
	defer unlock()
	// The caller leaves: its call ends, and with it the recheck.
	end()
	select {
	case <-answered:
	case <-testWait(t):
		t.Fatal("the recheck did not end with its call")
	}
	free, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-testWait(t):
			cancel()
		case <-free.Done():
		}
	}()
	if found, err := a.book.WithApplicationRecordContext(free, id, func(asks.Record, string, []string) error { return nil }); err != nil || !found {
		t.Fatal("the Book stayed held after the recheck ended", found, err)
	}
	// A dated caller's save answers within that caller's time while the
	// file is still held.
	revision, _, err := a.rights.policy.SelectorSnapshotContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	dated, stop := context.WithTimeout(ctx, datedCallerBudget)
	defer stop()
	started := time.Now()
	edit, _ := a.applyPermissionAllow(dated, f.run.f.panel, revision, id, func() error { return nil })
	if edit.Outcome == rwire.PolicyEditOutcomeApplied {
		t.Fatal("a save went through a held policy file", edit)
	}
	if took := time.Since(started); took > 2*decisionBudget+decisionBudget {
		t.Fatal("the dated save outlived its caller's time", took)
	}
}

// A dated caller with less than one decision's budget left when the save of
// a message Allow begins still has that budget for the save itself, so a
// policy file held a little longer than the caller's own time does not lose
// the Allow.
func TestMessagePermissionDatedSaveKeepsTheDecisionBudget(t *testing.T) {
	f, client, operator := messagePermissionFixture(t)
	ctx := f.run.ctx
	a := f.run.f.a
	first, err := requestPastBudget(t, ctx, client, messagePermissionIntent("other-agent", "dated-save"))
	if err != nil || first.Outcome != askswire.PermissionOutcomePending || first.Answer == nil {
		t.Fatal(first, err)
	}
	id := first.Answer.ID
	if out, err := operator.AnswerPermissionIfPendingContext(ctx, id, "allow"); err != nil || out.Outcome != askswire.OperatorDecisionOutcomeAnswered {
		t.Fatal(out, err)
	}
	revision, _, err := a.rights.policy.SelectorSnapshotContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// The caller's deadline is set when the policy file is taken: from then
	// it has less than one decision's budget.
	dated := newLateDeadline(ctx)
	directory := f.run.d
	readImage := directory.agentImage
	defer func() { directory.agentImage = readImage }()
	read := readImage
	if read == nil {
		read = readApplicationAgentImage
	}
	var held atomic.Bool
	released := make(chan struct{})
	directory.agentImage = func(c context.Context, program, binding string) (applicationAgentImage, error) {
		image, err := read(c, program, binding)
		if err != nil || program != f.otherProgram || !held.CompareAndSwap(false, true) {
			return image, err
		}
		// The policy file is held until the caller's own time has run out.
		unlock, err := cas.LockContext(ctx, a.rights.path, false)
		if err != nil {
			return image, err
		}
		dated.set(decisionBudget * 2 / 5)
		context.AfterFunc(dated, func() { unlock(); close(released) })
		return image, nil
	}
	edit, _, err := a.savePermissionEffect(dated, f.run.f.panel, revision, id, func() error { return nil }, false)
	if !held.Load() {
		t.Fatal("the save never read the receiver's image")
	}
	<-released
	if err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatal("the dated save lost the Allow behind the held policy file", edit, err)
	}
	if applied, err := a.rights.policy.AppliedFirstUseAllow(id); err != nil || !applied {
		t.Fatal("the Allow has no receipt", applied, err)
	}
}

// The policy file stays held for three decision budgets; a dated caller
// has two, so its save answers while the file is still held.
const (
	heldPastDecisions = 3 * decisionBudget
	datedCallerBudget = 2 * decisionBudget
)

// lateDeadline is a caller whose deadline is far until set, and then lies
// the given time ahead; it ends with DeadlineExceeded at that time.
type lateDeadline struct {
	context.Context
	mu       sync.Mutex
	deadline time.Time
	done     chan struct{}
	err      error
}

// lateDeadlineFar is the unset deadline: far past any wait in these tests.
const lateDeadlineFar = time.Hour

func newLateDeadline(parent context.Context) *lateDeadline {
	return &lateDeadline{Context: parent, deadline: time.Now().Add(lateDeadlineFar), done: make(chan struct{})}
}

func (c *lateDeadline) set(left time.Duration) {
	c.mu.Lock()
	c.deadline = time.Now().Add(left)
	c.mu.Unlock()
	time.AfterFunc(left, func() {
		c.mu.Lock()
		c.err = context.DeadlineExceeded
		c.mu.Unlock()
		close(c.done)
	})
}

func (c *lateDeadline) Deadline() (time.Time, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.deadline, true
}

func (c *lateDeadline) Done() <-chan struct{} { return c.done }

func (c *lateDeadline) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}
