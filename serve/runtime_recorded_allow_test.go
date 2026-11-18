package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	"github.com/openabstractions/abstraction-facade/go/grants"
	inference "github.com/openabstractions/abstraction-inference/go"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// waitAllowFlight waits for the runtime's completion of answer id.
func waitAllowFlight(t *testing.T, a *runtimeAsks, id string) *allowFlight {
	t.Helper()
	flight := a.completeAllow(id, rwire.Subject{})
	select {
	case <-flight.done:
	case <-t.Context().Done():
		t.Fatal("the completion did not end")
	}
	return flight
}

// The answering window closes before its Apply returns: the runtime still
// writes the rule, and the app's next decision is permitted with no second
// question.
func TestAllowCompletesWhenTheWindowIsGone(t *testing.T) {
	const action, resource = "abstraction.model/lookup", "hf"
	f := newOperatorAllowFixture(t, []string{action})
	q := f.question(t, action, resource)
	if _, outcome, err := f.a.book.AnswerApplication(q.ID, "allow"); err != nil || outcome != "answered" {
		t.Fatal(outcome, err)
	}
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	if edit, err := f.a.applyOperatorAllow(gone, f.panel, f.revision(t), q.ID, func() error { return nil }); edit.Outcome == rwire.PolicyEditOutcomeApplied && err == nil {
		t.Logf("the completion ended before the closed caller returned")
	}
	if flight := waitAllowFlight(t, f.a, q.ID); flight.outcome != allowSaved && flight.outcome != allowNotRecorded {
		t.Fatalf("completion %+v", flight)
	}
	if saved, err := f.a.rights.policy.AppliedFirstUseAllow(q.ID); err != nil || !saved {
		t.Fatalf("no receipt after the window closed: %v %v", saved, err)
	}
	if d := f.a.rights.policy.Decide(f.target, action, resource); d.Outcome != rwire.DecisionOutcomePermitted {
		t.Fatalf("decision after the window closed: %+v", d)
	}
	if again := f.a.admit(t.Context(), f.target, nil, action, resource); again != "" {
		t.Fatalf("a second question: %q", again)
	}
}

// fenceFixture records an operator Allow on the model host with the audit
// position read at the answer, the asking image kept, the Panel as its
// operator, and the runtime's own program configured.
func fenceFixture(t *testing.T, before func(f *operatorAllowFixture)) (*operatorAllowFixture, string) {
	t.Helper()
	return fenceFixtureAnswer(t, before, "allow")
}

// fenceFixtureAnswer is fenceFixture with the operator's answer option.
func fenceFixtureAnswer(t *testing.T, before func(f *operatorAllowFixture), option string) (*operatorAllowFixture, string) {
	t.Helper()
	const action, resource = "abstraction.model/lookup", "hf"
	f := newOperatorAllowFixture(t, []string{action})
	f.a.rights.operators = []string{filepath.Join(filepath.Dir(f.panel.Program), "openabstractions.exe")}
	policy := f.a.rights.policy
	f.a.book.SetAuditSeq(func() (uint64, string, error) { return policy.AuditMark(context.Background()) })
	asked := writeImage(t, f.target.Account, f.target.Program, []byte("the requester that asked"), time.Now())
	f.a.admit(t.Context(), f.target, func() asks.Publisher { return asks.Publisher{Image: asked} }, action, resource)
	q := f.question(t, action, resource)
	if before != nil {
		before(f)
	}
	if _, outcome, err := f.a.book.AnswerLegacyApplicationAs(q.ID, option, true, f.panel.Program, nil); err != nil || outcome != "answered" {
		t.Fatal(outcome, err)
	}
	return f, q.ID
}

func setRule(t *testing.T, f *operatorAllowFixture, permit *bool, by rwire.Subject) {
	t.Helper()
	if edit, err := f.a.rights.policy.ChangeRule(f.revision(t), f.target, "abstraction.model/lookup", "hf", rights.RuleEdit{Permit: permit, By: by, Exact: true}, func() error { return nil }); err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatalf("rule edit: %+v %v", edit, err)
	}
}

// A decision of the person after the answer replaces a waiting Allow: it is
// released with no rule written and no notice, and the app reads the
// current rules.
func TestLaterDecisionSupersedesARecordedAllow(t *testing.T) {
	yes, no := true, false
	for _, tc := range []struct {
		name   string
		before func(f *operatorAllowFixture)
		after  func(f *operatorAllowFixture)
		want   rwire.DecisionOutcome
	}{
		{name: "never", after: func(f *operatorAllowFixture) { setRule(t, f, &no, f.panel) }, want: rwire.DecisionOutcomeDenied},
		{name: "remove", after: func(f *operatorAllowFixture) {
			setRule(t, f, &yes, f.panel)
			setRule(t, f, nil, f.panel)
		}, want: rwire.DecisionOutcomeNotGranted},
		{name: "factory reset", before: func(f *operatorAllowFixture) {
			if edit, err := f.a.rights.policy.ChangeRule(f.revision(t), f.target, "abstraction.model/lookup", "other", rights.RuleEdit{Permit: &yes, By: f.panel, Exact: true}, func() error { return nil }); err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
				t.Fatal(edit, err)
			}
		}, after: func(f *operatorAllowFixture) {
			for _, p := range []string{f.path, rights.AuditPathFor(f.path)} {
				if err := os.Remove(p); err != nil {
					t.Fatal(err)
				}
			}
			f.a.rights.policy.Close()
			p, err := rights.LoadDecisionPolicy(f.path, []string{"abstraction.model/lookup"})
			closePolicyAtCleanup(t, p)
			if err != nil {
				t.Fatal(err)
			}
			f.a.rights.policy = p
		}, want: rwire.DecisionOutcomeNotGranted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, id := fenceFixture(t, tc.before)
			tc.after(f)
			if flight := waitAllowFlight(t, f.a, id); flight.outcome != allowSuperseded {
				t.Fatalf("completion %+v", flight)
			}
			if _, found, err := f.a.book.ApplicationRecord(id); err != nil || found {
				t.Fatalf("the replaced Allow stayed: %t %v", found, err)
			}
			if saved, err := f.a.rights.policy.AppliedFirstUseAllow(id); err != nil || saved {
				t.Fatalf("a replaced Allow was saved: %v %v", saved, err)
			}
			if d := f.a.rights.policy.Decide(f.target, "abstraction.model/lookup", "hf"); d.Outcome != tc.want {
				t.Fatalf("decision %+v", d)
			}
		})
	}
	t.Run("app removed", func(t *testing.T) {
		f, id := fenceFixture(t, nil)
		if err := f.a.releaseAllowsOf("", f.target.Program); err != nil {
			t.Fatal(err)
		}
		if _, found, err := f.a.book.ApplicationRecord(id); err != nil || found {
			t.Fatalf("the removed app's Allow stayed: %t %v", found, err)
		}
	})
}

// A Remove the person made before the answer never releases the Allow:
// only entries after the answer's audit mark decide.
func TestEarlierRemoveNeverReleasesAnAllow(t *testing.T) {
	yes := true
	f, id := fenceFixture(t, func(f *operatorAllowFixture) {
		setRule(t, f, &yes, f.panel)
		setRule(t, f, nil, f.panel)
	})
	if flight := waitAllowFlight(t, f.a, id); flight.outcome != allowSaved {
		t.Fatalf("completion %+v", flight)
	}
}

// A chain rebuilt after the answer to the same length, as a reset and new
// edits leave it, has another entry at the answer's sequence: the state was
// replaced and the Allow is released.
func TestRebuiltChainReplacesAWaitingAllow(t *testing.T) {
	yes := true
	other := func(f *operatorAllowFixture, resource string) {
		if edit, err := f.a.rights.policy.ChangeRule(f.revision(t), f.target, "abstraction.model/lookup", resource, rights.RuleEdit{Permit: &yes, By: f.panel, Exact: true}, func() error { return nil }); err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
			t.Fatal(edit, err)
		}
	}
	f, id := fenceFixture(t, func(f *operatorAllowFixture) { other(f, "first") })
	record, _, _ := f.a.book.ApplicationRecord(id)
	for _, p := range []string{f.path, rights.AuditPathFor(f.path)} {
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
	f.a.rights.policy.Close()
	p, err := rights.LoadDecisionPolicy(f.path, []string{"abstraction.model/lookup"})
	closePolicyAtCleanup(t, p)
	if err != nil {
		t.Fatal(err)
	}
	f.a.rights.policy = p
	other(f, "second")
	if seq, hash, err := p.AuditMark(t.Context()); err != nil || seq != record.AuditSeq || hash == record.AuditHash {
		t.Fatalf("the rebuilt chain: %d %s %v, answer %d %s", seq, hash, err, record.AuditSeq, record.AuditHash)
	}
	if flight := waitAllowFlight(t, f.a, id); flight.outcome != allowSuperseded || flight.cause != rights.LaterDecisionReplaced {
		t.Fatalf("completion %+v", flight)
	}
}

// An edit the runtime made on its own after the answer replaces nothing:
// the waiting Allow is saved.
func TestAutomaticRepinCarriesAWaitingAllow(t *testing.T) {
	yes := true
	f, id := fenceFixture(t, nil)
	setRule(t, f, &yes, f.a.rights.self())
	if flight := waitAllowFlight(t, f.a, id); flight.outcome != allowSaved {
		t.Fatalf("completion %+v", flight)
	}
	if saved, err := f.a.rights.policy.AppliedFirstUseAllow(id); err != nil || !saved {
		t.Fatalf("no receipt: %v %v", saved, err)
	}
}

// A subject move OA makes after the answer, as an update that moves an app
// does, removes the person's rule from the old path; it is OA's own edit
// and replaces nothing, so the waiting Allow is saved. Rules OA ensures or
// carries name the runtime as their setter and read as automatic too.
func TestAutomaticMoveCarriesAWaitingAllow(t *testing.T) {
	yes := true
	f, id := fenceFixture(t, func(f *operatorAllowFixture) { setRule(t, f, &yes, f.panel) })
	moved := rwire.Subject{Account: f.target.Account, Program: filepath.Join(filepath.Dir(f.target.Program), "moved", "requester.exe")}
	if _, err := f.a.rights.policy.MoveSubjectRules(t.Context(), f.target, moved, rights.RuleEdit{By: f.a.rights.self(), Why: "test move"}, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if flight := waitAllowFlight(t, f.a, id); flight.outcome != allowSaved {
		t.Fatalf("completion after the move %+v", flight)
	}
}

// An Allow recorded with no kept image of the unsigned program that asked,
// because its file could not be read at admission, pins nothing: it is
// released and the app asks again.
func TestAllowWithoutAskedImageAsksAgain(t *testing.T) {
	const action, resource = "abstraction.model/lookup", "hf"
	f := newOperatorAllowFixture(t, []string{action})
	policy := f.a.rights.policy
	f.a.book.SetAuditSeq(func() (uint64, string, error) { return policy.AuditMark(context.Background()) })
	q := f.question(t, action, resource)
	if q.AskerImage != nil {
		t.Fatalf("a missing file kept an image: %+v", q.AskerImage)
	}
	writeImage(t, f.target.Account, f.target.Program, []byte("an unsigned requester"), time.Now())
	if _, outcome, err := f.a.book.AnswerLegacyApplicationAs(q.ID, "allow", true, f.panel.Program, nil); err != nil || outcome != "answered" {
		t.Fatal(outcome, err)
	}
	if flight := waitAllowFlight(t, f.a, q.ID); flight.outcome != allowSuperseded || flight.cause != "no_asker_image" {
		t.Fatalf("completion %+v", flight)
	}
	if again := f.a.admit(t.Context(), f.target, nil, action, resource); again == "" || again == q.ID {
		t.Fatalf("no fresh question: %q", again)
	}
}

// An audit entry without a subject that removed a rule the person had set
// makes the app ask again.
func TestUnattributedRemovalAsksAgain(t *testing.T) {
	yes := true
	f, id := fenceFixture(t, func(f *operatorAllowFixture) { setRule(t, f, &yes, f.panel) })
	if err := f.a.rights.policy.Revoke(f.target, "abstraction.model/lookup", "hf"); err != nil {
		t.Fatal(err)
	}
	if flight := waitAllowFlight(t, f.a, id); flight.outcome != allowSuperseded {
		t.Fatalf("completion %+v", flight)
	}
	if again := f.a.admit(t.Context(), f.target, nil, "abstraction.model/lookup", "hf"); again == "" || again == id {
		t.Fatalf("no fresh question: %q", again)
	}
}

// An answer a responder recorded for the person is never completed by the
// runtime: no rule is written for it.
func TestAgentAnswerIsNeverCompleted(t *testing.T) {
	const action, resource = "abstraction.model/lookup", "hf"
	f := newOperatorAllowFixture(t, []string{action})
	q := f.question(t, action, resource)
	if _, outcome, err := f.a.book.AnswerApplicationAsResponder(q.ID, "allow", filepath.Join(filepath.Dir(f.panel.Program), "agent.exe"), nil); err != nil || outcome != "answered" {
		t.Fatal(outcome, err)
	}
	if flight := waitAllowFlight(t, f.a, q.ID); flight.outcome != allowNotRecorded {
		t.Fatalf("completion %+v", flight)
	}
	if saved, err := f.a.rights.policy.AppliedFirstUseAllow(q.ID); err != nil || saved {
		t.Fatalf("a responder's Allow was saved: %v %v", saved, err)
	}
	if d := f.a.rights.policy.Decide(f.target, action, resource); d.Outcome == rwire.DecisionOutcomePermitted {
		t.Fatalf("a responder's Allow permits: %+v", d)
	}
}

// An app removed while its Allow waits, and registered again, is asked
// afresh: the old Allow gives the new registration nothing.
func TestRemovedAndRegisteredAgainAsksAfresh(t *testing.T) {
	const action, resource = "abstraction.model/lookup", "hf"
	f, id := fenceFixture(t, nil)
	if err := f.a.releaseAllowsOf("", f.target.Program); err != nil {
		t.Fatal(err)
	}
	if flight := waitAllowFlight(t, f.a, id); flight.outcome != allowNotRecorded {
		t.Fatalf("completion after removal %+v", flight)
	}
	if again := f.a.admit(t.Context(), f.target, nil, action, resource); again == "" || again == id {
		t.Fatalf("no fresh question after the app returned: %q", again)
	}
	if d := f.a.rights.policy.Decide(f.target, action, resource); d.Outcome != rwire.DecisionOutcomeNotGranted {
		t.Fatalf("decision %+v", d)
	}
}

// A first-use Allow a published Book recorded with no audit position, no
// operator and no asking image ends at the first start. With the installed
// Panel configured, as on every PC, it is completed and the app is
// permitted. A runtime with no Panel has no program to set the rule: the
// Allow is released and the app asks again. It never waits.
func TestUpgradeBookWithoutFence(t *testing.T) {
	const action, resource = "abstraction.model/lookup", "model:fixture"
	for _, tc := range []struct {
		version, allowed string
	}{
		{"0.9.0", "31cf450bf3017b2106f79dc702d06621"},
		{"0.9.1-preview.4", "43f7c574d2f8cd112f5582e0dac28763"},
	} {
		for _, panel := range []bool{true, false} {
			name := tc.version + "/panel"
			if !panel {
				name = tc.version + "/no panel"
			}
			t.Run(name, func(t *testing.T) {
				f := newOperatorAllowFixture(t, []string{action})
				if err := os.WriteFile(f.bookPath, publishedPermissionsBook(t, tc.version, f.target.Account), 0o600); err != nil {
					t.Fatal(err)
				}
				f.reload(t, []string{action})
				f.a.rights.operators = []string{filepath.Join(filepath.Dir(f.panel.Program), "openabstractions.exe")}
				if panel {
					f.a.rights.panels = panelRoster{imagePaths: []string{f.panel.Program}}
				}
				record, found, err := f.a.book.ApplicationRecord(tc.allowed)
				if err != nil || !found || record.AuditMarked() || record.Operator != "" || record.AskerImage != nil {
					t.Fatalf("the published Allow: %+v %v %v", record, found, err)
				}
				stop := f.a.followRights(t.Context())
				defer stop()
				flight := waitAllowFlight(t, f.a, tc.allowed)
				saved, err := f.a.rights.policy.AppliedFirstUseAllow(tc.allowed)
				program := rwire.Subject{Account: f.target.Account, Program: publishedProgramPath("permission-allow")}
				d := f.a.rights.policy.Decide(program, action, resource)
				if panel {
					if err != nil || !saved || d.Outcome != rwire.DecisionOutcomePermitted {
						t.Fatalf("the published Allow was not completed: %+v %v %v %+v", flight, saved, err, d)
					}
					return
				}
				if flight.outcome != allowRefused || flight.cause != "setter" || err != nil || saved || d.Outcome == rwire.DecisionOutcomePermitted {
					t.Fatalf("the Allow without a setter did not end: %+v %v %v %+v", flight, saved, err, d)
				}
				if _, found, err := f.a.book.ApplicationRecord(tc.allowed); err != nil || found {
					t.Fatalf("the Allow without a setter stayed: %t %v", found, err)
				}
			})
		}
	}
}

// An Allow a responder recorded before this start, as an earlier version
// left it, is released when the runtime starts following rights: no rule is
// written and the app asks the person afresh.
func TestResponderAllowIsReleasedAtStart(t *testing.T) {
	const action, resource = "abstraction.model/lookup", "hf"
	f := newOperatorAllowFixture(t, []string{action})
	q := f.question(t, action, resource)
	if _, outcome, err := f.a.book.AnswerApplicationAsResponder(q.ID, "allow", filepath.Join(filepath.Dir(f.panel.Program), "agent.exe"), nil); err != nil || outcome != "answered" {
		t.Fatal(outcome, err)
	}
	f.a.rights.policy.Close()
	f.reload(t, []string{action})
	stop := f.a.followRights(t.Context())
	defer stop()
	if _, found, err := f.a.book.ApplicationRecord(q.ID); err != nil || found {
		t.Fatalf("the responder's Allow stayed: %t %v", found, err)
	}
	if saved, err := f.a.rights.policy.AppliedFirstUseAllow(q.ID); err != nil || saved {
		t.Fatalf("a responder's Allow was saved: %v %v", saved, err)
	}
	if again := f.a.admit(t.Context(), f.target, nil, action, resource); again == "" || again == q.ID {
		t.Fatalf("no fresh question: %q", again)
	}
}

// published090Allow is the answered first-use Allow of the published 0.9.0
// Book: no audit position, no operator, no asking image.
const published090Allow = "31cf450bf3017b2106f79dc702d06621"

// publishedProgram is a program path as the published Books name it.
var publishedProgram = regexp.MustCompile(`C:\\\\oa-test\\\\([^\\"]+)\\\\app\.exe`)

// publishedProgramPath is the program named name in the published Books as
// publishedPermissionsBook gives them.
func publishedProgramPath(name string) string {
	if runtime.GOOS != "windows" {
		return "/oa-test/" + name + "/app.exe"
	}
	return `C:\oa-test\` + name + `\app.exe`
}

// publishedFingerprint is an admission's program fingerprint in a Book.
var publishedFingerprint = regexp.MustCompile(`,"program_hash":"[0-9a-f]{64}"`)

// publishedPermissionsBook is the permissions Book version wrote, owned by
// account, as publishedBookFile gives it.
func publishedPermissionsBook(t *testing.T, version, account string) []byte {
	t.Helper()
	return publishedBookFile(t, version, "permissions.json", account)
}

// publishedBookFile is the Book file name that version wrote, owned by
// account. Off Windows its program paths become absolute paths of this
// system, as the asks corpus reads them, and the admissions' program
// fingerprints, hashes over those paths, are left for the Book to fill.
func publishedBookFile(t *testing.T, version, name, account string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(privateInput(t, "..", "openabstractions-flat", "abstraction-asks", "go", "testdata", "published"), version, name))
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		raw = publishedProgram.ReplaceAll(raw, []byte("/oa-test/$1/app.exe"))
		raw = publishedFingerprint.ReplaceAll(raw, nil)
	}
	return bytes.ReplaceAll(raw, []byte("FIXTURE-ACCOUNT"), []byte(account))
}

// publishedFirstUseFixture opens the published 0.9.0 first-use Book with the
// runtime's operators configured and no Panel.
func publishedFirstUseFixture(t *testing.T) *operatorAllowFixture {
	t.Helper()
	const action = "abstraction.model/lookup"
	f := newOperatorAllowFixture(t, []string{action})
	if err := os.WriteFile(f.bookPath, publishedPermissionsBook(t, "0.9.0", f.target.Account), 0o600); err != nil {
		t.Fatal(err)
	}
	f.reload(t, []string{action})
	f.a.rights.operators = []string{filepath.Join(filepath.Dir(f.panel.Program), "openabstractions.exe")}
	return f
}

// An audit entry without a subject that removed a rule on the Allow's
// target is a later decision, also when the runtime itself had set that
// rule: who removed it is unknown, and the app asks again.
func TestUnattributedRemovalOfARuntimeRuleAsksAgain(t *testing.T) {
	yes := true
	var self rwire.Subject
	f, id := fenceFixture(t, func(f *operatorAllowFixture) {
		self = f.a.rights.self()
		setRule(t, f, &yes, self)
	})
	if removed, err := f.a.rights.policy.RevokeResourcePermits(t.Context(), f.target.Account, []string{"abstraction.model/lookup"}, "hf", []byte(`"hf"`)); err != nil || removed != 1 {
		t.Fatalf("the removal without a subject: %d %v", removed, err)
	}
	if flight := waitAllowFlight(t, f.a, id); flight.outcome != allowSuperseded || flight.cause != rights.LaterDecisionUnattributed {
		t.Fatalf("completion %+v", flight)
	}
	if _, found, err := f.a.book.ApplicationRecord(id); err != nil || found {
		t.Fatalf("the Allow stayed: %t %v", found, err)
	}
}

// An Allow without an audit position is completed when the kept audit no
// longer starts at its first entry and no Block is in force on its target,
// whatever the answer's time.
func TestRotatedAuditKeepsAnUnmarkedAllow(t *testing.T) {
	for _, future := range []bool{false, true} {
		name := "answer before the kept audit"
		if future {
			name = "answer time far in the future"
		}
		t.Run(name, func(t *testing.T) { rotatedAuditKeeps(t, future) })
	}
}

func rotatedAuditKeeps(t *testing.T, future bool) {
	yes := true
	f := publishedFirstUseFixture(t)
	if future {
		// A clock set forward at the answer: no time decides.
		setAnswerTimeTo(t, f, published090Allow, time.Now().AddDate(100, 0, 0))
	}
	f.a.rights.panels = panelRoster{imagePaths: []string{f.panel.Program}}
	for _, resource := range []string{"first", "second", "third"} {
		if edit, err := f.a.rights.policy.ChangeRule(f.revision(t), f.target, "abstraction.model/lookup", resource, rights.RuleEdit{Permit: &yes, By: f.panel, Exact: true}, func() error { return nil }); err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
			t.Fatal(edit, err)
		}
	}
	// The oldest entry leaves the kept audit, as its rotation leaves it.
	audit := rights.AuditPathFor(f.path)
	raw, err := os.ReadFile(audit)
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok := bytes.Cut(raw, []byte("\n"))
	if !ok || len(rest) == 0 {
		t.Fatalf("the audit holds one entry: %q", raw)
	}
	if err := os.WriteFile(audit, rest, 0o600); err != nil {
		t.Fatal(err)
	}
	if flight := waitAllowFlight(t, f.a, published090Allow); flight.outcome != allowSaved {
		t.Fatalf("completion %+v", flight)
	}
	if saved, err := f.a.rights.policy.AppliedFirstUseAllow(published090Allow); err != nil || !saved {
		t.Fatalf("an Allow past the kept audit was not saved: %v %v", saved, err)
	}
}

// An installed runtime with no Panel file at start and none at the attempt
// has no Panel: the Allow is released and the app asks again.
func TestInstalledRuntimeWithoutAPanelReleasesTheAllow(t *testing.T) {
	f := publishedFirstUseFixture(t)
	exe := filepath.Join(t.TempDir(), oasetup.OaProgramFiles(oasetup.OaRuntimeProgramStems)[0])
	_, panels := operatorSiblings(exe, "")
	if len(panels.configured) != 1 || panels.configured[0].present {
		t.Fatalf("the installed runtime's Panel: %+v", panels.configured)
	}
	f.a.rights.panels = panels
	flight := waitAllowFlight(t, f.a, published090Allow)
	if flight.outcome != allowRefused || flight.cause != "setter" {
		t.Fatalf("completion %+v", flight)
	}
	if _, found, err := f.a.book.ApplicationRecord(published090Allow); err != nil || found {
		t.Fatalf("the Allow stayed: %t %v", found, err)
	}
}

// setAnswerTimeTo rewrites the recorded answer time of id in the Book file
// to when, keeping the file's canonical bytes apart from that one value.
func setAnswerTimeTo(t *testing.T, f *operatorAllowFixture, id string, when time.Time) {
	t.Helper()
	old, _, err := f.a.book.ApplicationRecord(id)
	if err != nil {
		t.Fatal(err)
	}
	when = when.UTC()
	from, _ := json.Marshal(old.Answered)
	to, _ := json.Marshal(when)
	raw, err := os.ReadFile(f.bookPath)
	if err != nil {
		t.Fatal(err)
	}
	if n := bytes.Count(raw, from); n != 1 {
		t.Fatalf("the answer time of %s is in the Book file %d times", id, n)
	}
	if err := os.WriteFile(f.bookPath, bytes.Replace(raw, from, to, 1), 0o600); err != nil {
		t.Fatal(err)
	}
	if moved, _, err := f.a.book.ApplicationRecord(id); err != nil || !moved.Answered.Equal(when) {
		t.Fatalf("the Book did not read the moved time: %+v %v", moved, err)
	}
}

// Recorded Allows that wait for the app registrations say so once per start,
// with their number, and stay unsaved until the registrations are read.
func TestRecordedAllowsWaitingForRegistrationsSayWhyOnce(t *testing.T) {
	f, id := fenceFixture(t, nil)
	f.a.rights.allowsReady = func() bool { return false }
	var out bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&out, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	f.a.completeRecordedAllows(t.Context())
	f.a.completeRecordedAllows(t.Context())
	if lines := strings.Count(out.String(), "wait until the app registrations are read"); lines != 1 {
		t.Fatalf("%d lines name the wait for the registrations:\n%s", lines, out.String())
	}
	if !strings.Contains(out.String(), "allows=1") {
		t.Fatalf("the line does not count the waiting Allows:\n%s", out.String())
	}
	if saved, err := f.a.rights.policy.AppliedFirstUseAllow(id); err != nil || saved {
		t.Fatalf("an Allow was saved before the registrations were read: %v %v", saved, err)
	}
}

// An Allow whose asking program has no file waits, and its cause names why
// the program's image could not be read.
func TestAnUnreadAskingImageNamesWhy(t *testing.T) {
	r, a, book := inputAsks(t)
	gone := rwire.Subject{Account: r.owner, Program: filepath.Join(t.TempDir(), "gone.exe")}
	asked := &inference.Asked{}
	if d := r.decideAsking(inference.WithAsked(t.Context(), asked), gone, inference.ActionComplete, "host:deepseek"); d.Outcome != rwire.DecisionOutcomeNotGranted || len(asked.IDs()) != 1 {
		t.Fatalf("decision %+v questions %v", d, asked.IDs())
	}
	id := asked.IDs()[0]
	if _, _, err := book.AnswerApplication(id, "allow"); err != nil {
		t.Fatal(err)
	}
	snapshot, err := r.policy.OperatorSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	panel := rwire.Subject{Account: r.owner, Program: appProgram("panel")}
	edit, err := a.applyOperatorAllow(t.Context(), panel, snapshot.Revision, id, func() error { return nil })
	if edit.Outcome == rwire.PolicyEditOutcomeApplied || !errors.Is(err, rights.ErrAskerPathUnread) {
		t.Fatalf("the Allow %+v %v", edit, err)
	}
	if class := grants.PermissionErrorClass(err); !strings.HasSuffix(class, ": no program file at the path") {
		t.Fatalf("cause %q names no reason", class)
	}
}
