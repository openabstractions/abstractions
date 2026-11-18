//go:build windows

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	asksservice "github.com/openabstractions/abstraction-asks/go/application"
	cas "github.com/openabstractions/abstraction-cas/go"
	facade "github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-facade/go/grants"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-identity/listen"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// answerUndoRuntime is the runtime's rights and asks composed by their own
// composers, configured onto a listening runtime host as runRuntime does,
// with this test program as the installed Asks presenter. Only the app's own
// action is registered by the test; every asks action comes from the
// runtime's composition.
type answerUndoRuntime struct {
	r       *runtimeRights
	a       *runtimeAsks
	changes *rightsChanges
	machine *facade.Machine
	agent   rwire.Subject
	app     rwire.Subject
	session asks.PresentationSession
}

func newAnswerUndoRuntime(t *testing.T, actions ...string) *answerUndoRuntime {
	t.Helper()
	// A callback that reads the Book under its own lock panics here
	// instead of hanging the Undo.
	t.Cleanup(asks.CheckBookLockReentry())
	ctx, cancel := runtimeTestContext(t, t.Context())
	t.Cleanup(cancel)
	options, _ := isolatedRuntime(t)
	options.stateDir = t.TempDir()
	r, err := composeRights(options)
	closeRightsAtCleanup(t, r)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.close)
	// The shipped runtime admits no program as the person's direct editor
	// but the Panel window.
	r.operatorDirect = nil
	// The installed Panel, as the setter of the person's own rules.
	panel := filepath.Join(t.TempDir(), "Abstraction Panel.exe")
	if err := os.WriteFile(panel, []byte("MZ"), 0o755); err != nil {
		t.Fatal(err)
	}
	r.operators = append(r.operators, panel)
	r.panels.imagePaths = append(r.panels.imagePaths, panel)
	a, err := composeAsks(options, r, func(err error) { t.Log(err) })
	if err != nil || a == nil {
		t.Fatalf("asks %v", err)
	}
	exe := testProgram(t)
	held, err := openPanelImage(ctx, fileid.Self, exe, fileid.FollowLocalLinks)
	if err != nil {
		t.Fatal(err)
	}
	r.panels.presenters = append(r.panels.presenters, held)
	r.panels.presenterPaths = append(r.panels.presenterPaths, exe)
	changesCtx, stopChanges := context.WithCancel(ctx)
	var changes *rightsChanges
	opts, _, _ := memoryRuntime(t, ctx, func(o *host.Options) {
		a.configure(o)
		changes = r.configureChanges(changesCtx, o, a)
		if err := r.configure(o, runtimeComposedActions(*o)); err != nil {
			t.Fatal(err)
		}
		a.openAfterRights(ctx, r.policy, r.policyOutage)
		if err := r.install(o.RightsActions, installationRules(*o, nil)); err != nil {
			t.Fatal(err)
		}
	})
	t.Cleanup(func() { stopChanges(); changes.wait() })
	t.Cleanup(a.followRights(ctx))
	for _, action := range actions {
		if err := r.policy.RegisterAction(action); err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	return &answerUndoRuntime{r: r, a: a, changes: changes, machine: fixtureMachine(t, opts.Endpoint),
		agent:   rwire.Subject{Account: r.owner, Program: filepath.Join(dir, "claude.exe")},
		app:     rwire.Subject{Account: r.owner, Program: filepath.Join(dir, "comfyui.exe")},
		session: asks.PresentationSession{Account: r.owner, Session: "1"}}
}

// show claims and starts the presentation of id, as the presenter does when
// its window is drawn.
func (f *answerUndoRuntime) show(t *testing.T, id string) {
	t.Helper()
	claim, err := f.a.book.ClaimPresentation(f.session, id)
	if err != nil || claim.ID != id {
		claim, err = f.a.book.ClaimPresentation(f.session)
	}
	if err != nil || claim.ID != id {
		t.Fatalf("claim %+v %v", claim, err)
	}
	if ok, err := f.a.book.StartPresentation(f.session, claim.Token); !ok || err != nil {
		t.Fatal("the presentation did not start", err)
	}
	t.Cleanup(func() { f.a.book.ReleasePresentation(f.session, claim.Token, true) })
}

// revision reads the policy revision through the operator, as the
// presenter does just before it sends the Undo.
func (f *answerUndoRuntime) revision(t *testing.T, operator interface {
	ListPolicyContext(context.Context, string, int64) (rwire.PolicyPage, error)
}) string {
	t.Helper()
	page, err := operator.ListPolicyContext(t.Context(), "", 1)
	if err != nil || page.Outcome != rwire.PolicyPageOutcomePage {
		t.Fatalf("policy page %+v %v", page, err)
	}
	return page.Revision
}

// personNoed reports the person's No for the agent on the exact answer
// target, and that the agent can no longer answer for it.
func (f *answerUndoRuntime) personNoed(t *testing.T, program, action, resource string) {
	t.Helper()
	name, err := asks.FirstUseAnswerResource(program, action, resource, "allow")
	if err != nil {
		t.Fatal(err)
	}
	read := f.r.policy.ReadRule(f.agent, asks.AnswerAction, name)
	if read.Outcome != rwire.RuleReadOutcomeFound || read.Record == nil || read.Record.Rule.Permit {
		t.Fatalf("the person's No for the agent was not written: %+v", read)
	}
	if _, err := f.a.exactDelegation(f.agent, program, action, resource, "allow"); !errors.Is(err, asksservice.ErrResponderForbidden) {
		t.Fatalf("the agent could still answer for that target: %v", err)
	}
}

// The presenter's Undo of an agent's lasting first-use Allow, through the
// runtime's own operator: one press after the revision read applies, also
// when another edit lands between the read and the press. The agent's
// Allow goes, the person's earlier Allow stays and the person's No keeps the
// agent from answering that question again.
func TestPresenterUndoOfAFirstUseAllowThroughTheOperator(t *testing.T) {
	const action = "abstraction.model/lookup"
	for _, between := range []bool{false, true} {
		name := "read then press"
		if between {
			name = "another edit between"
		}
		t.Run(name, func(t *testing.T) {
			f := newAnswerUndoRuntime(t, action)
			resource, kept := "models", "other-models"
			permission, err := asks.NewPermissionRequest(asks.PermissionTarget{Account: f.r.owner, Program: f.app.Program, Action: action, Resource: resource})
			if err != nil {
				t.Fatal(err)
			}
			record, _, err := f.a.book.AskPermissionFrom(f.a.scope, "runtime", "undo-path", permission, listen.Seen{}, asks.Publisher{})
			if err != nil {
				t.Fatal(err)
			}
			f.show(t, record.ID)
			if err := f.r.policy.Set(f.app, action, kept, true); err != nil {
				t.Fatal(err)
			}
			if err := f.r.policy.Set(f.agent, asks.AnswerAction, rights.MetaScopeApps, true); err != nil {
				t.Fatal(err)
			}
			if _, _, err := f.a.book.AnswerApplicationAsResponder(record.ID, "allow", f.agent.Program, func(asks.Record, string) error { return nil }); err != nil {
				t.Fatal(err)
			}
			if edit, err := f.r.policy.ChangeRulesUnderAnswer(f.agent, f.app, []string{action}, resource, "agent allow", record.ID, func() error { return nil }); err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
				t.Fatalf("the agent's Allow %+v %v", edit, err)
			}
			operator, err := f.machine.ResolveRightsOperator(t.Context(), facade.Requirements{Scope: facade.ScopeLocal})
			if err != nil {
				t.Fatal(err)
			}
			expected := f.revision(t, operator)
			if between {
				if err := f.r.policy.Set(f.app, action, "third-models", false); err != nil {
					t.Fatal(err)
				}
			}
			edit, err := operator.RevokeAnswerPermitsContext(t.Context(), expected, f.agent, f.app, []string{action}, resource, record.ID)
			if err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
				t.Fatalf("one press did not apply: %+v %v", edit, err)
			}
			if d := f.r.policy.Decide(f.app, action, resource); d.Outcome == rwire.DecisionOutcomePermitted {
				t.Fatal("the agent's Allow stayed")
			}
			if d := f.r.policy.Decide(f.app, action, kept); d.Outcome != rwire.DecisionOutcomePermitted {
				t.Fatalf("the person's earlier Allow went: %v", d.Outcome)
			}
			f.personNoed(t, f.app.Program, action, resource)
		})
	}
}

// The presenter's Undo of an agent's lasting Allow of a typed application
// permission, through the runtime's own selector operator: one press after
// the revision read applies, also when another edit lands between. The
// agent's rules go, the person's earlier Allow stays and the person's No
// keeps the agent from answering it again.
func TestPresenterUndoOfATypedAllowThroughTheOperator(t *testing.T) {
	for _, between := range []bool{false, true} {
		name := "read then press"
		if between {
			name = "another edit between"
		}
		t.Run(name, func(t *testing.T) {
			f := newAnswerUndoRuntime(t)
			p, err := grants.ApplicationPermission(f.app, "app:editor", "Editor", "read")
			if err != nil {
				t.Fatal(err)
			}
			rules, _, ok := grants.ApplicationPermissionRules(p.Effect)
			if !ok {
				t.Fatal("no application rules")
			}
			for _, rule := range rules {
				if err := f.r.policy.RegisterAction(rule.Action); err != nil {
					t.Fatal(err)
				}
			}
			const kept = "app:viewer"
			if err := f.r.policy.Set(f.app, rules[0].Action, kept, true); err != nil {
				t.Fatal(err)
			}
			record, outcome, err := f.a.book.AskTypedPermissionOccurrenceAuthorizedFrom(f.a.scope, "runtime", "typed-undo-path", p, listen.Seen{}, asks.Publisher{}, func() error { return nil })
			if err != nil || outcome != "pending" {
				t.Fatal(outcome, err)
			}
			f.show(t, record.ID)
			if _, outcome, err := f.a.book.AnswerTypedPermissionAsResponderAuthorized(record.ID, "allow", f.agent.Program, func(asks.Record, string) error { return nil }); err != nil || outcome != "answered" {
				t.Fatal(outcome, err)
			}
			if err := f.r.policy.Set(f.agent, asks.AnswerAction, rights.MetaScopeApps, true); err != nil {
				t.Fatal(err)
			}
			if edit, err := f.r.policy.ChangeLegacyPermissionEffectUnderAnswer(t.Context(), f.agent, p.Effect, "agent allow", record.ID, true, func() error { return nil }); err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
				t.Fatalf("the agent's Allow %+v %v", edit, err)
			}
			for _, rule := range rules {
				if d := f.r.policy.Decide(f.app, rule.Action, rule.Resource); d.Outcome != rwire.DecisionOutcomePermitted {
					t.Fatalf("the agent's Allow did not stand: %s %v", rule.Action, d.Outcome)
				}
			}
			operator, err := f.machine.ResolveRightsOperator(t.Context(), facade.Requirements{Scope: facade.ScopeLocal})
			if err != nil {
				t.Fatal(err)
			}
			selector, err := f.machine.ResolveRightsOperatorV2(t.Context(), facade.Requirements{Scope: facade.ScopeLocal})
			if err != nil {
				t.Fatal(err)
			}
			expected := f.revision(t, operator)
			if between {
				if err := f.r.policy.Set(f.app, rules[0].Action, "app:third", false); err != nil {
					t.Fatal(err)
				}
			}
			edit, err := selector.UndoPermissionEffectContext(t.Context(), expected, record.ID)
			if err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
				t.Fatalf("one press did not apply: %+v %v", edit, err)
			}
			for _, rule := range rules {
				if d := f.r.policy.Decide(f.app, rule.Action, rule.Resource); d.Outcome == rwire.DecisionOutcomePermitted {
					t.Fatalf("the agent's Allow stayed: %s", rule.Action)
				}
				f.personNoed(t, rule.Subject.Program, rule.Action, rule.Resource)
			}
			if d := f.r.policy.Decide(f.app, rules[0].Action, kept); d.Outcome != rwire.DecisionOutcomePermitted {
				t.Fatalf("the person's earlier Allow went: %v", d.Outcome)
			}
		})
	}
}

// The presenter's Undo saves the person's No and removes the agent's Allow
// in one conditional edit. A commit that fails leaves neither: the Allow
// stays and no No is saved. The press then applies in one edit: one new
// revision, and its audit entries all name the one state it wrote.
func TestScopedUndoIsOneEdit(t *testing.T) {
	const action = "abstraction.model/lookup"
	f := newAnswerUndoRuntime(t, action)
	const resource = "models"
	permission, err := asks.NewPermissionRequest(asks.PermissionTarget{Account: f.r.owner, Program: f.app.Program, Action: action, Resource: resource})
	if err != nil {
		t.Fatal(err)
	}
	record, _, err := f.a.book.AskPermissionFrom(f.a.scope, "runtime", "one-edit", permission, listen.Seen{}, asks.Publisher{})
	if err != nil {
		t.Fatal(err)
	}
	f.show(t, record.ID)
	if err := f.r.policy.Set(f.agent, asks.AnswerAction, rights.MetaScopeApps, true); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.a.book.AnswerApplicationAsResponder(record.ID, "allow", f.agent.Program, func(asks.Record, string) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if edit, err := f.r.policy.ChangeRulesUnderAnswer(f.agent, f.app, []string{action}, resource, "agent allow", record.ID, func() error { return nil }); err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatalf("the agent's Allow %+v %v", edit, err)
	}
	name, err := asks.FirstUseAnswerResource(f.app.Program, action, resource, "allow")
	if err != nil {
		t.Fatal(err)
	}
	no, err := f.changes.PrepareAnswerUndo(t.Context(), rwire.Subject{}, record.ID)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := f.r.policy.OperatorSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if read := f.r.policy.ReadRule(f.agent, asks.AnswerAction, name); read.Outcome == rwire.RuleReadOutcomeFound {
		t.Fatalf("PrepareAnswerUndo wrote the No: %+v", read)
	}
	failed := cas.WithCommitCheck(rights.WithAnswerUndoNo(t.Context(), no), func() error { return errors.New("the commit fails") })
	if edit, err := f.r.policy.RevokeAnswerPermitsContext(failed, snapshot.Revision, f.agent, f.app, []string{action}, resource, record.ID, func() error { return nil }); err == nil && edit.Outcome == rwire.PolicyEditOutcomeApplied {
		t.Fatalf("a failed commit applied: %+v", edit)
	}
	if d := f.r.policy.Decide(f.app, action, resource); d.Outcome != rwire.DecisionOutcomePermitted {
		t.Fatalf("a failed commit removed the Allow: %v", d.Outcome)
	}
	if read := f.r.policy.ReadRule(f.agent, asks.AnswerAction, name); read.Outcome == rwire.RuleReadOutcomeFound {
		t.Fatalf("a failed commit saved the No: %+v", read)
	}
	operator, err := f.machine.ResolveRightsOperator(t.Context(), facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		t.Fatal(err)
	}
	expected := f.revision(t, operator)
	// The audit records each change of an edit as one entry, all naming the
	// state that edit wrote.
	audit := func() []string {
		raw, err := os.ReadFile(rights.AuditPathFor(f.r.path))
		if err != nil {
			t.Fatal(err)
		}
		var states []string
		for _, line := range bytes.Split(bytes.TrimSpace(raw), []byte("\n")) {
			var entry struct{ State string }
			if err := json.Unmarshal(line, &entry); err != nil {
				t.Fatal(err)
			}
			states = append(states, entry.State)
		}
		return states
	}
	entries := len(audit())
	edit, err := operator.RevokeAnswerPermitsContext(t.Context(), expected, f.agent, f.app, []string{action}, resource, record.ID)
	if err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatalf("the press did not apply: %+v %v", edit, err)
	}
	written := map[string]bool{}
	for _, state := range audit()[entries:] {
		written[state] = true
	}
	if len(written) != 1 {
		t.Fatalf("the Undo wrote %d states, want 1", len(written))
	}
	if now, err := f.r.policy.OperatorSnapshot(); err != nil || edit.Revision == expected || now.Revision != edit.Revision {
		t.Fatalf("the Undo's revision %q from %q, now %+v %v", edit.Revision, expected, now, err)
	}
	if d := f.r.policy.Decide(f.app, action, resource); d.Outcome == rwire.DecisionOutcomePermitted {
		t.Fatal("the agent's Allow stayed")
	}
	f.personNoed(t, f.app.Program, action, resource)
}
