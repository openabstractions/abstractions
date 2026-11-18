package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

func messageRegistrationFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func requireMessageRetirementDelta(t *testing.T, before, after []byte, resource string) {
	t.Helper()
	var saved, current map[string]json.RawMessage
	if err := json.Unmarshal(before, &saved); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(after, &current); err != nil {
		t.Fatal(err)
	}
	var rows []json.RawMessage
	if err := json.Unmarshal(saved["rules"], &rows); err != nil {
		t.Fatal(err)
	}
	var kept []json.RawMessage
	for _, row := range rows {
		var rule struct {
			Permit   bool
			Action   string
			Resource string
		}
		if err := json.Unmarshal(row, &rule); err != nil {
			t.Fatal(err)
		}
		if !rule.Permit || rule.Action != ActionApplicationMessage || rule.Resource != resource {
			kept = append(kept, row)
		}
	}
	if len(kept) == len(rows) {
		t.Fatal("test state has no matching message permit")
	}
	saved["rules"], _ = json.Marshal(kept)
	for _, key := range []string{"profile", "order", "audit_head"} {
		delete(saved, key)
		delete(current, key)
	}
	want, _ := json.Marshal(saved)
	got, _ := json.Marshal(current)
	if !bytes.Equal(want, got) {
		t.Fatalf("retirement changed protected permission state: got %s want %s", got, want)
	}
}

func TestMessageBindingLegacyRetiresAnsweredOccurrenceAndExactPermits(t *testing.T) {
	for _, lostReply := range []bool{false, true} {
		t.Run(map[bool]string{false: "normal", true: "restart"}[lostReply], func(t *testing.T) {
			run := messagePartiesFixture(t)
			f, r := run.f, run.f.a.rights
			if err := r.configureMessagePermits(run.d); err != nil {
				t.Fatal(err)
			}
			if err := r.policy.Set(f.answerer, ActionApplicationMessage, "app:receiver", true); err != nil {
				t.Fatal(err)
			}
			if err := r.policy.Set(f.cli, ActionApplicationMessage, "app:receiver", false); err != nil {
				t.Fatal(err)
			}
			if err := r.policy.Set(f.answerer, ActionApplicationMessage, "app:unrelated", true); err != nil {
				t.Fatal(err)
			}
			if err := r.policy.RegisterAction(ActionApplicationRead); err != nil {
				t.Fatal(err)
			}
			if err := r.policy.Set(f.panel, ActionApplicationRead, "app:receiver", false); err != nil {
				t.Fatal(err)
			}
			if _, err := r.startMarker(); err != nil {
				t.Fatal(err)
			}
			if err := r.writeMarkerContext(run.ctx, defaultsMarker{Applied: []appliedRule{{
				f.panel.Program, ActionApplicationRead, "app:receiver",
			}}}); err != nil {
				t.Fatal(err)
			}
			beforeRights := messageRegistrationFile(t, r.path)
			beforeMarker := messageRegistrationFile(t, r.marker)
			pending := f.a.admit(t.Context(), f.answerer, nil, ActionApplicationMessage, "app:receiver")
			answered := f.a.admit(t.Context(), f.cli, nil, ActionApplicationMessage, "app:receiver")
			if pending == "" || answered == "" {
				t.Fatal("question admission", pending, answered)
			}
			if _, _, err := f.a.book.AnswerApplication(answered, "allow"); err != nil {
				t.Fatal(err)
			}
			if lostReply {
				before := run.d.changed
				block := run.d.messageBlock
				run.d.messageBlock = func(ctx context.Context, name string) error {
					if err := block(ctx, name); err != nil {
						return err
					}
					return errors.New("lost invalidation reply")
				}
				if got := run.d.remove(run.ctx, f.panel, "receiver"); got.Outcome != wire.ApplicationOutcomeUnavailable {
					t.Fatal(got)
				}
				select {
				case <-before:
				default:
					t.Fatal("durable removal reservation was not observed")
				}
				snapshot, err := r.policy.OperatorSnapshot()
				if err != nil {
					t.Fatal(err)
				}
				policy, err := rights.LoadDecisionPolicy(filepath.Join(filepath.Dir(f.panel.Program), "decisions.json"), snapshot.Catalog)
				closePolicyAtCleanup(t, policy)
				if err != nil {
					t.Fatal(err)
				}
				r.policy = policy
				policy.MetaHolder, policy.RefreshMetaHolder = r.refuseAnswerer, r.refreshApplicationRoles
				run.start(t)
				agent1478Attach(t, run)
				run.d.roleDecode = func([]byte, string) (bool, error) { return false, nil }
				if err := run.d.attachApplicationV3(run.ctx, registration1459Decoder); err != nil {
					t.Fatal(err)
				}
				r.applications = run.d
				if err := r.configureMessagePermits(run.d); err != nil {
					t.Fatal(err)
				}
			}
			if got := run.d.remove(run.ctx, f.panel, "receiver"); got.Outcome != wire.ApplicationOutcomeApplied {
				t.Fatal(got)
			}
			afterRights := messageRegistrationFile(t, r.path)
			requireMessageRetirementDelta(t, beforeRights, afterRights, "app:receiver")
			if !bytes.Equal(beforeMarker, messageRegistrationFile(t, r.marker)) {
				t.Fatal("message retirement changed automatic-permission receipts")
			}
			for _, id := range []string{pending, answered} {
				if _, found, err := f.a.book.ApplicationRecord(id); err != nil || found {
					t.Fatal("old occurrence retained", id, found, err)
				}
			}
			if got := r.policy.Decide(f.answerer, ActionApplicationMessage, "app:receiver"); got.Outcome == rwire.DecisionOutcomePermitted {
				t.Fatal(got)
			}
			if got := r.policy.Decide(f.cli, ActionApplicationMessage, "app:receiver"); got.Outcome != rwire.DecisionOutcomeDenied {
				t.Fatal("Block removed", got)
			}
			if got := r.policy.Decide(f.answerer, ActionApplicationMessage, "app:unrelated"); got.Outcome != rwire.DecisionOutcomePermitted {
				t.Fatal("other target changed", got)
			}
			if err := r.policy.Set(f.answerer, ActionApplicationMessage, "app:receiver", true); err == nil {
				t.Fatal("absent target permit accepted")
			}
			agent1478Register(t, run, "receiver", f.lemonade.Program)
			if got := r.policy.Decide(f.answerer, ActionApplicationMessage, "app:receiver"); got.Outcome == rwire.DecisionOutcomePermitted {
				t.Fatal("permit followed recreated receiver", got)
			}
			if !bytes.Equal(afterRights, messageRegistrationFile(t, r.path)) || !bytes.Equal(beforeMarker, messageRegistrationFile(t, r.marker)) {
				t.Fatal("recreating the receiver changed the remaining rules or receipts")
			}
		})
	}
}

func TestMessageBindingLegacyRemovesOnlyQuestionsWithoutMatchingPermits(t *testing.T) {
	run := messagePartiesFixture(t)
	f, r := run.f, run.f.a.rights
	if err := r.configureMessagePermits(run.d); err != nil {
		t.Fatal(err)
	}
	if err := r.policy.Set(f.cli, ActionApplicationMessage, "app:receiver", false); err != nil {
		t.Fatal(err)
	}
	if err := r.policy.Set(f.answerer, ActionApplicationMessage, "app:unrelated", true); err != nil {
		t.Fatal(err)
	}
	matching := f.a.admit(t.Context(), f.answerer, nil, ActionApplicationMessage, "app:receiver")
	other := f.a.admit(t.Context(), f.cli, nil, ActionApplicationMessage, "app:unrelated")
	if matching == "" || other == "" || matching == other {
		t.Fatal("separate question fixtures were not admitted")
	}
	before := messageRegistrationFile(t, r.path)
	if got := run.d.remove(run.ctx, f.panel, "receiver"); got.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal(got)
	}
	if !bytes.Equal(before, messageRegistrationFile(t, r.path)) {
		t.Fatal("removal changed the Rights file with no matching permit")
	}
	if _, found, err := f.a.book.ApplicationRecord(matching); found || err != nil {
		t.Fatal("matching question was kept", found, err)
	}
	if _, found, err := f.a.book.ApplicationRecord(other); !found || err != nil {
		t.Fatal("unrelated question was retired", found, err)
	}
}

func TestMessageBindingLegacyInitialPublicationInvalidatesRetainedPermit(t *testing.T) {
	run := messagePartiesFixture(t)
	f, r := run.f, run.f.a.rights
	// Retained state may predate provider admission and name an absent app.
	if err := r.policy.Set(f.answerer, ActionApplicationMessage, "app:fresh", true); err != nil {
		t.Fatal(err)
	}
	if err := r.policy.Set(f.cli, ActionApplicationMessage, "app:fresh", false); err != nil {
		t.Fatal(err)
	}
	if err := r.configureMessagePermits(run.d); err != nil {
		t.Fatal(err)
	}
	beforeRights := messageRegistrationFile(t, r.path)
	block := run.d.messageBlock
	failed := true
	run.d.messageBlock = func(ctx context.Context, name string) error {
		if err := block(ctx, name); err != nil {
			return err
		}
		if failed {
			return errors.New("lost initial publication reply")
		}
		return nil
	}
	descriptor := wire.ApplicationDescriptor{Name: "fresh", Program: f.lemonade.Program, Title: "New receiver"}
	before := run.d.changed
	if got := run.d.register(run.ctx, f.panel, descriptor); got.Outcome != wire.ApplicationOutcomeUnavailable {
		t.Fatal(got)
	}
	select {
	case <-before:
	default:
		t.Fatal("durable publication reservation was not observed")
	}
	if mark := run.d.unconfirmed["fresh"]; !mark.Removing {
		t.Fatal("no durable publication reservation")
	}
	if got := r.policy.Decide(f.answerer, ActionApplicationMessage, "app:fresh"); got.Outcome == rwire.DecisionOutcomePermitted {
		t.Fatal("old permit inherited", got)
	}
	afterRetirement := messageRegistrationFile(t, r.path)
	requireMessageRetirementDelta(t, beforeRights, afterRetirement, "app:fresh")
	failed = false
	if got := run.d.register(run.ctx, f.panel, descriptor); got.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal(got)
	}
	if !bytes.Equal(afterRetirement, messageRegistrationFile(t, r.path)) {
		t.Fatal("finishing publication changed the remaining Rights rows")
	}
	agent1478Set(t, run, "fresh", "", true)
	answer(t, f, agent1478Question(t, run, "fresh").ID, "keep")
	agent1478Wait(t, run, "fresh", "enrolled")
	if got := r.policy.Decide(f.answerer, ActionApplicationMessage, "app:fresh"); got.Outcome == rwire.DecisionOutcomePermitted {
		t.Fatal("old permit survived enrollment", got)
	}
}

func TestMessageBindingConcurrentPreparedPermitCannotFollowRemoval(t *testing.T) {
	run := messagePartiesFixture(t)
	f, r := run.f, run.f.a.rights
	if err := r.configureMessagePermits(run.d); err != nil {
		t.Fatal(err)
	}
	prepared, release := make(chan struct{}), make(chan struct{})
	oldRefresh := r.policy.RefreshMetaHolder
	defer func() { r.policy.RefreshMetaHolder = oldRefresh }()
	r.policy.RefreshMetaHolder = func(ctx context.Context) error {
		if err := r.refreshApplicationRoles(ctx); err != nil {
			return err
		}
		close(prepared)
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	done := make(chan error, 1)
	go func() { done <- r.policy.Set(f.answerer, ActionApplicationMessage, "app:receiver", true) }()
	<-prepared
	if got := run.d.remove(run.ctx, f.panel, "receiver"); got.Outcome != wire.ApplicationOutcomeApplied {
		close(release)
		t.Fatal(got)
	}
	close(release)
	if err := <-done; err == nil {
		t.Fatal("prepared permit followed removed receiver")
	}
	if got := r.policy.Decide(f.answerer, ActionApplicationMessage, "app:receiver"); got.Outcome == rwire.DecisionOutcomePermitted {
		t.Fatal(got)
	}
}

func TestFirstUseAllowRetriesOneOldMessageFactBeforeSaving(t *testing.T) {
	run := messagePartiesFixture(t)
	f, r := run.f, run.f.a.rights
	if err := r.configureMessagePermits(run.d); err != nil {
		t.Fatal(err)
	}
	id := f.a.admit(t.Context(), f.answerer, nil, ActionApplicationMessage, "app:receiver")
	if id == "" {
		t.Fatal("question unavailable")
	}
	if _, _, err := f.a.book.AnswerApplication(id, "allow"); err != nil {
		t.Fatal(err)
	}
	snapshot, err := r.policy.OperatorSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	refresh := r.policy.RefreshMetaHolder
	defer func() { r.policy.RefreshMetaHolder = refresh }()
	ctx, cancel := context.WithCancel(run.life)
	defer cancel()
	if _, ok := ctx.Deadline(); ok {
		t.Fatal("fixture caller has a deadline")
	}
	var preparations, reports int
	remove := r.policy.OnChangeChecked(func() error { reports++; return nil })
	defer remove()
	r.policy.RefreshMetaHolder = func(ctx context.Context) error {
		// The save and the rights refresh wait within the answering call's
		// lifetime and set no deadline of their own, on the first attempt
		// and the retry.
		if _, ok := ctx.Deadline(); ok {
			return errors.New("test: the save set a deadline of its own")
		}
		if err := refresh(ctx); err != nil {
			return err
		}
		preparations++
		if preparations == 1 {
			roles := run.d.roles.Load()
			if roles == nil || roles.messaging == nil || len(roles.messaging.inputs) == 0 {
				return errors.New("test: prepared message facts unavailable")
			}
			// Simulate a prepared snapshot from before an unrelated file change.
			// The current receiver and actual registration files stay intact.
			oldRoles, oldFacts := *roles, *roles.messaging
			oldFacts.inputs = slices.Clone(oldFacts.inputs)
			oldFacts.inputs[0].raw = append(slices.Clone(oldFacts.inputs[0].raw), ' ')
			oldRoles.messaging = &oldFacts
			run.d.roles.Store(&oldRoles)
		}
		return nil
	}
	edit, err := f.a.applyOperatorAllow(ctx, f.panel, snapshot.Revision, id, func() error { return nil })
	if err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied || preparations != 2 || reports != 1 {
		t.Fatalf("edit=%+v err=%v preparations=%d reports=%d", edit, err, preparations, reports)
	}
	if saved, err := r.policy.AppliedFirstUseAllow(id); err != nil || !saved {
		t.Fatalf("same occurrence receipt: saved=%v err=%v", saved, err)
	}
}

func TestMessageBindingPersonAllowPreparesBeforeBookAndCannotReplayAfterRemoval(t *testing.T) {
	run := messagePartiesFixture(t)
	f, r := run.f, run.f.a.rights
	if err := r.configureMessagePermits(run.d); err != nil {
		t.Fatal(err)
	}
	id := f.a.admit(t.Context(), f.answerer, nil, ActionApplicationMessage, "app:receiver")
	if id == "" {
		t.Fatal("question unavailable")
	}
	if _, _, err := f.a.book.AnswerApplication(id, "allow"); err != nil {
		t.Fatal(err)
	}
	snapshot, err := r.policy.OperatorSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	out, err := f.a.applyOperatorAllow(run.ctx, f.panel, snapshot.Revision, id, func() error { return nil })
	if err != nil || out.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatal(out, err)
	}
	if got := r.policy.Decide(f.answerer, ActionApplicationMessage, "app:receiver"); got.Outcome != rwire.DecisionOutcomePermitted {
		t.Fatal(got)
	}
	if got := run.d.remove(run.ctx, f.panel, "receiver"); got.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal(got)
	}
	snapshot, err = r.policy.OperatorSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if out, err := f.a.applyOperatorAllow(run.ctx, f.panel, snapshot.Revision, id, func() error { return nil }); err != nil || out.Outcome == rwire.PolicyEditOutcomeApplied {
		t.Fatal("retired Allow replayed", out, err)
	}
}
