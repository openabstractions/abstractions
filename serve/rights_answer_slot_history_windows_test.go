//go:build windows

package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/grants"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// The permissions of a 0.9.0 account and of the same account after the
// build of 29 December (.48), with answer permits as those versions wrote
// them: no slot. Removing a row takes its copy on the moved app and the
// answer's other row of one action, and keeps the file at @9, which those
// versions read. The first answer of this version writes @10, and the file
// as it stood before is kept beside it as decisions.before-10.json, which
// still reads at @9.
func TestEarlierAccountAnswerRowsAndKeptFile(t *testing.T) {
	for _, history := range []string{"agents", "after-48-agents"} {
		t.Run(history, func(t *testing.T) {
			state := t.TempDir()
			self := probeSelf()
			copyAccountHistory(t, filepath.Join(accountHistory090, history), state, map[string]string{
				"{{STATE}}": state, "{{SELF}}": self.Program, "{{SELFDIR}}": filepath.Dir(self.Program), "{{ACCOUNT}}": self.Account,
				"{{SHARED}}": accountHistoryShared(t),
			})
			path := rightsDecisionPath(state)
			app := earlierAnswerRows(t, path)
			catalog, err := grants.SelectorPermissionDefinitions(grants.SelectorServices{})
			if err != nil {
				t.Fatal(err)
			}
			p, err := rights.LoadDecisionPolicyWithDefinitions(path, rwire.ResourceActions, catalog)
			closePolicyAtCleanup(t, p)
			if err != nil {
				t.Fatal(err)
			}
			p.ResourceFamily = startPermitFamily
			native := rwire.Subject{Account: self.Account, Program: self.Program}
			admit := func() error { return nil }
			revision := func() string {
				snapshot, err := p.OperatorSnapshot()
				if err != nil {
					t.Fatal(err)
				}
				return snapshot.Revision
			}
			moved := rwire.Subject{Account: app.Account, Program: filepath.Join(filepath.Dir(app.Program), "moved", filepath.Base(app.Program))}
			if got := p.Decide(moved, ActionApplicationMessage, "app:history-reader").Outcome; got != rwire.DecisionOutcomePermitted {
				t.Fatalf("the moved copy before: %v", got)
			}
			for _, resource := range []string{"app:history-reader", "app:history-one"} {
				if edit, err := p.ChangeRule(revision(), app, ActionApplicationMessage, resource, rights.RuleEdit{By: native, Family: true}, admit); err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
					t.Fatalf("remove %s: %+v %v", resource, edit, err)
				}
			}
			for _, target := range []struct {
				subject  rwire.Subject
				resource string
			}{{moved, "app:history-reader"}, {app, "app:history-two"}} {
				if got := p.Decide(target.subject, ActionApplicationMessage, target.resource).Outcome; got == rwire.DecisionOutcomePermitted {
					t.Fatalf("%s on %s stayed after its row was removed", target.resource, target.subject.Program)
				}
			}
			if got := p.Decide(app, ActionApplicationMessage, "app:oa-codex-integration").Outcome; history == "agents" && got != rwire.DecisionOutcomePermitted {
				t.Fatalf("the person's own permit: %v", got)
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if profile := decisionProfileOf(t, before); profile != "rights-decisions@9" {
				t.Fatalf("a removal wrote %s", profile)
			}
			if _, err := os.Stat(rights.EarlierDecisionPath(path)); !os.IsNotExist(err) {
				t.Fatalf("a copy was kept before any slot: %v", err)
			}
			permit := true
			if edit, err := p.ChangeRules(revision(), []rwire.PolicyRule{{Subject: app, Action: ActionApplicationMessage, Resource: "app:history-three", Permit: true}}, rights.RuleEdit{Permit: &permit, By: native, QuestionID: "q-3"}, admit); err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
				t.Fatalf("answer: %+v %v", edit, err)
			}
			after, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if profile := decisionProfileOf(t, after); profile != "rights-decisions@10" || !bytes.Contains(after, []byte(`"answer_slot":1`)) {
				t.Fatalf("the first answer wrote %s", profile)
			}
			kept, err := os.ReadFile(rights.EarlierDecisionPath(path))
			if err != nil || !bytes.Equal(kept, before) {
				t.Fatalf("decisions.before-10.json is not the file as it stood: %v", err)
			}
			earlier, err := rights.LoadDecisionPolicyWithDefinitions(rights.EarlierDecisionPath(path), rwire.ResourceActions, catalog)
			closePolicyAtCleanup(t, earlier)
			if err != nil {
				t.Fatal(err)
			}
			if got := earlier.Decide(app, ActionApplicationMessage, "app:history-three").Outcome; got == rwire.DecisionOutcomePermitted {
				t.Fatalf("the kept file holds the new answer: %v", got)
			}
		})
	}
}

// earlierAnswerRows adds to the decision file at path the answer permits of
// a version before @10 and returns their subject: question q-1's permit on
// app:history-reader and its copy on the app's moved place, and question
// q-2's permits on two receivers of one action. The file leaves its audit
// out; the permits come from no audited edit.
func earlierAnswerRows(t *testing.T, path string) rwire.Subject {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var file map[string]json.RawMessage
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	var rules []json.RawMessage
	if err := json.Unmarshal(file["rules"], &rules); err != nil {
		t.Fatal(err)
	}
	var app rwire.Subject
	for _, raw := range rules {
		var r struct {
			Subject rwire.Subject `json:"subject"`
			Action  string        `json:"action"`
		}
		if err := json.Unmarshal(raw, &r); err != nil {
			t.Fatal(err)
		}
		if r.Action == ActionApplicationMessage {
			app = r.Subject
			break
		}
	}
	if app.Program == "" {
		t.Fatal("the history holds no message permit")
	}
	moved := rwire.Subject{Account: app.Account, Program: filepath.Join(filepath.Dir(app.Program), "moved", filepath.Base(app.Program))}
	type earlierRule struct {
		Subject    rwire.Subject `json:"subject"`
		Action     string        `json:"action"`
		Resource   string        `json:"resource"`
		Permit     bool          `json:"permit"`
		SetBy      rwire.Subject `json:"set_by"`
		SetAt      string        `json:"set_at"`
		QuestionID string        `json:"answer_question_id"`
	}
	out := rules
	for _, r := range []earlierRule{
		{app, ActionApplicationMessage, "app:history-reader", true, app, "2026-12-30T03:41:36.404Z", "q-1"},
		{moved, ActionApplicationMessage, "app:history-reader", true, app, "2026-12-30T03:41:36.404Z", "q-1"},
		{app, ActionApplicationMessage, "app:history-one", true, app, "2026-12-30T03:41:36.404Z", "q-2"},
		{app, ActionApplicationMessage, "app:history-two", true, app, "2026-12-30T03:41:36.404Z", "q-2"},
	} {
		b, _ := json.Marshal(r)
		out = append(out, b)
	}
	file["rules"], _ = json.Marshal(out)
	delete(file, "audit_head")
	if err := os.Remove(rights.AuditPathFor(path)); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	written, err := canonicalDecisionMembers(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, written, 0o600); err != nil {
		t.Fatal(err)
	}
	sortRightsRules(t, filepath.Dir(filepath.Dir(path)))
	return app
}

// canonicalDecisionMembers writes the decision file's members in the order
// the store writes them.
func canonicalDecisionMembers(file map[string]json.RawMessage) ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteByte('{')
	first := true
	for _, name := range []string{"order", "profile", "actions", "rules", "applied_operator_answers", "descriptions", "selector_rules", "bundle_origins",
		"applied_typed_answers", "default_switches", "applied_connects", "migrated_connects", "publisher_bindings", "image_pins", "audit_head"} {
		v, ok := file[name]
		if !ok {
			continue
		}
		if !first {
			buf.WriteByte(',')
		}
		first = false
		key, _ := json.Marshal(name)
		buf.Write(key)
		buf.WriteByte(':')
		buf.Write(v)
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

// decisionProfileOf reads the profile of a decision file's bytes.
func decisionProfileOf(t *testing.T, raw []byte) string {
	t.Helper()
	var file struct {
		Profile string `json:"profile"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	return file.Profile
}
