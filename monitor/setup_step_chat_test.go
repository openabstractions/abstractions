package main

import (
	"context"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/grants"
	inference "github.com/openabstractions/abstraction-inference/go"
	rights "github.com/openabstractions/abstraction-rights/go"
	rightsclient "github.com/openabstractions/abstraction-rights/go/client"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// policyOperator edits a real rights decision policy in a temporary folder,
// the store the runtime's rights service decides from. by is the setter the
// service establishes for the editing party: this Panel, or the person's
// own prompt.
type policyOperator struct {
	p  *rights.DecisionPolicy
	by rightsclient.Subject
}

func (o policyOperator) ReadRuleContext(_ context.Context, subject rightsclient.Subject, action, resource string) (rightsclient.RuleRead, error) {
	return o.p.ReadRule(subject, action, resource), nil
}

func (o policyOperator) SetRuleForContext(ctx context.Context, expected string, rule rightsclient.PolicyRule, ttl time.Duration, why string) (rightsclient.PolicyEdit, error) {
	permit := rule.Permit
	// The service's SetRuleFor is an exact edit (authorization/operator.go).
	return o.p.ChangeRuleContext(ctx, expected, rule.Subject, rule.Action, rule.Resource, rights.RuleEdit{Permit: &permit, By: o.by, TTL: ttl, Why: why, Exact: true}, func() error { return nil })
}

func (o policyOperator) RevokeRuleContext(ctx context.Context, expected string, subject rightsclient.Subject, action, resource string) (rightsclient.PolicyEdit, error) {
	return o.p.ChangeRuleContext(ctx, expected, subject, action, resource, rights.RuleEdit{By: o.by}, func() error { return nil })
}

// set writes one rule as by would, outside Setup: the person's own answer.
func (o policyOperator) set(t *testing.T, subject rightsclient.Subject, resource string, permit bool, why string) {
	t.Helper()
	read := o.p.ReadRule(subject, inference.ActionComplete, resource)
	edit, err := o.SetRuleForContext(context.Background(), read.Revision, rightsclient.PolicyRule{Subject: subject, Action: inference.ActionComplete, Resource: resource, Permit: permit}, 0, why)
	if err != nil || edit.Outcome != rightsclient.PolicyEditOutcomeApplied {
		t.Fatalf("set %s: %+v, %v", resource, edit, err)
	}
}

// chatRights is a real rights policy with this Panel's operator and the
// person's prompt as two setters, and an app's program file.
type chatRights struct {
	policy        *rights.DecisionPolicy
	panel, person policyOperator
	subject       rightsclient.Subject
}

func newChatRights(t *testing.T) chatRights {
	t.Helper()
	dir := t.TempDir()
	program := filepath.Join(dir, "Programs", "app", "App.exe")
	if err := os.MkdirAll(filepath.Dir(program), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(program, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	policy, err := rights.LoadDecisionPolicy(filepath.Join(dir, "decisions.json"), []string{inference.ActionComplete, grants.ContentWriteAction, grants.ContentReadAction})
	if err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	panel, err := rights.NormalizeDecisionSubject(rightsclient.Subject{Account: account.Uid, Program: self})
	if err != nil {
		t.Fatal(err)
	}
	prompt := filepath.Join(dir, "prompt.exe")
	if err := os.WriteFile(prompt, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	person, err := rights.NormalizeDecisionSubject(rightsclient.Subject{Account: account.Uid, Program: prompt})
	if err != nil {
		t.Fatal(err)
	}
	return chatRights{policy: policy, panel: policyOperator{policy, panel}, person: policyOperator{policy, person},
		subject: rightsclient.Subject{Account: account.Uid, Program: program}}
}

// Shared owner (grants.WriteProduct): a picture Setup writes its approved
// rules as product grants too. A Don't allow and a first-use permit the
// person holds on the picture engine's host stay as they set them; the
// rules no rule held yet are written.
func TestPictureSetupLeavesThePersonsRule(t *testing.T) {
	approved, err := picturePermissionRules()
	if err != nil {
		t.Fatal(err)
	}
	complete := approved[0]
	if complete.Action != inference.ActionComplete {
		t.Fatalf("the picture rules start with %+v", complete)
	}
	for _, permit := range []bool{false, true} {
		c := newChatRights(t)
		c.person.set(t, c.subject, complete.Resource, permit, "the person's")
		result, err := writeApprovedPermissions(context.Background(), c.panel, c.subject, approved)
		if err != nil || len(result.Held) != 1 || len(result.Written) != len(approved)-1 {
			t.Fatalf("permit=%v: %+v, %v", permit, result, err)
		}
		read := c.policy.ReadRule(c.subject, complete.Action, complete.Resource)
		if read.Record == nil || read.Record.Rule.Permit != permit || read.Record.Why != "the person's" {
			t.Fatalf("permit=%v: the person's rule changed: %+v", permit, read)
		}
		for _, rule := range approved[1:] {
			if read := c.policy.ReadRule(c.subject, rule.Action, rule.Resource); read.Record == nil || read.Record.Why != approvedInSetup {
				t.Fatalf("%s on %s was not written: %+v", rule.Action, rule.Resource, read)
			}
		}
	}
}

type fakeGrantRules struct {
	rules   []rightsclient.PolicyRule
	why     map[string]string
	setBy   map[string]rightsclient.Subject
	revoked []rightsclient.PolicyRule
}

func (f *fakeGrantRules) ListPolicyContext(context.Context, string, int64) (rightsclient.PolicyPage, error) {
	return rightsclient.PolicyPage{Outcome: rightsclient.PolicyPageOutcomePage, Revision: "r1", Catalog: []string{inference.ActionComplete}, Rules: f.rules, Complete: true}, nil
}

func (f *fakeGrantRules) ReadRuleContext(_ context.Context, subject rightsclient.Subject, action, resource string) (rightsclient.RuleRead, error) {
	for _, rule := range f.rules {
		if rule.Subject == subject && rule.Action == action && rule.Resource == resource {
			return rightsclient.RuleRead{Outcome: rightsclient.RuleReadOutcomeFound, Revision: "r1",
				Record: &rightsclient.RuleRecord{Rule: rule, SetBy: f.setBy[subject.Program], SetAt: "2026-11-01T12:00:00.000Z", Why: f.why[subject.Program]}}, nil
		}
	}
	return rightsclient.RuleRead{Outcome: rightsclient.RuleReadOutcomeUnknown, Revision: "r1"}, nil
}

func (f *fakeGrantRules) RevokeRuleContext(_ context.Context, expected string, subject rightsclient.Subject, action, resource string) (rightsclient.PolicyEdit, error) {
	if expected != "r1" {
		return rightsclient.PolicyEdit{Outcome: rightsclient.PolicyEditOutcomeConflict, Revision: "r1"}, nil
	}
	for i, rule := range f.rules {
		if rule.Subject == subject && rule.Action == action && rule.Resource == resource {
			f.revoked = append(f.revoked, rule)
			f.rules = append(f.rules[:i], f.rules[i+1:]...)
			return rightsclient.PolicyEdit{Outcome: rightsclient.PolicyEditOutcomeApplied, Revision: "r2"}, nil
		}
	}
	return rightsclient.PolicyEdit{Outcome: rightsclient.PolicyEditOutcomeConflict, Revision: "r1"}, nil
}

// CONV-U1: Activity lists each chat permission Setup wrote once, as a
// timeline row with Undo, and Undo removes exactly that rule. Setup's
// setters are this Panel and OpenAbstractions' runtime, which writes the
// requesting app's rule (ruling 2026-12-05 batch 2, item 6). A rule with
// another reason, or with Setup's reason text but another setter, is
// neither listed nor undone here.
func TestActivityListsSetupPermissionsWithUndo(t *testing.T) {
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	panel := rightsclient.Subject{Account: account.Uid, Program: filepath.Join(root, "Abstraction Panel.exe")}
	rule := func(program string) rightsclient.PolicyRule {
		return rightsclient.PolicyRule{Subject: rightsclient.Subject{Account: account.Uid, Program: filepath.Join(root, program)}, Action: inference.ActionComplete, Resource: "host:" + setup.ChatHost, Permit: true}
	}
	runtime := rightsclient.Subject{Account: account.Uid, Program: filepath.Join(root, "openabstractions.exe")}
	setupRule, requested, personRule, lookalike := rule("coder.exe"), rule("requester.exe"), rule("other.exe"), rule("copy.exe")
	f := &fakeGrantRules{rules: []rightsclient.PolicyRule{setupRule, requested, personRule, lookalike},
		why: map[string]string{setupRule.Subject.Program: setupChatProvenance, requested.Subject.Program: setupChatProvenance,
			personRule.Subject.Program: "allowed at first use", lookalike.Subject.Program: setupChatProvenance},
		setBy: map[string]rightsclient.Subject{setupRule.Subject.Program: panel, requested.Subject.Program: runtime,
			personRule.Subject.Program: panel, lookalike.Subject.Program: lookalike.Subject}}
	before, titles := setupGrantOperator, ownProgramTitles
	t.Cleanup(func() { setupGrantOperator, ownProgramTitles = before, titles })
	ownProgramTitles = func() []oaProgramTitle {
		return []oaProgramTitle{{panel.Program, oaPanelTitle}, {runtime.Program, oaProductTitle}}
	}
	setupGrantOperator = func(context.Context) (setupGrantRules, rightsclient.Subject, error) { return f, panel, nil }
	h := newTestPanel(t).handler("test-key")
	got := panelRequest(t, h, "/activity/setup-grants", nil)
	body := got.Body.String()
	if got.Code != http.StatusOK || strings.Count(body, `"undo"`) != 2 || !strings.Contains(body, `coder.exe`) || !strings.Contains(body, `requester.exe`) ||
		strings.Contains(body, "other.exe") || strings.Contains(body, "copy.exe") ||
		!strings.Contains(body, "Setup let it use the coding model on this computer") {
		t.Fatalf("list: %d %s", got.Code, body)
	}
	for _, other := range []rightsclient.PolicyRule{personRule, lookalike} {
		undo := activityUndo{Program: other.Subject.Program, Action: other.Action, Resource: other.Resource}
		if got := panelRequest(t, h, "/activity/setup-grants", undo); got.Code != http.StatusConflict || len(f.revoked) != 0 {
			t.Fatalf("undo of %s: %d revoked %v", other.Subject.Program, got.Code, f.revoked)
		}
	}
	undo := activityUndo{Program: setupRule.Subject.Program, Action: setupRule.Action, Resource: setupRule.Resource}
	got = panelRequest(t, h, "/activity/setup-grants", undo)
	if got.Code != http.StatusOK || len(f.revoked) != 1 || f.revoked[0] != setupRule || !strings.Contains(got.Body.String(), "Undone") {
		t.Fatalf("undo: %d %s revoked %v", got.Code, got.Body.String(), f.revoked)
	}
	if got := panelRequest(t, h, "/activity/setup-grants", undo); got.Code != http.StatusConflict {
		t.Fatalf("a second undo: %d", got.Code)
	}
	undo = activityUndo{Program: requested.Subject.Program, Action: requested.Action, Resource: requested.Resource}
	if got := panelRequest(t, h, "/activity/setup-grants", undo); got.Code != http.StatusOK || len(f.revoked) != 2 || f.revoked[1] != requested {
		t.Fatalf("undo of the runtime's rule: %d revoked %v", got.Code, f.revoked)
	}
}
