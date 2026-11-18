package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// A 0.9.0 runtime that could not read its own publisher moved the Panel's
// operator rules to the Panel's publisher subject and bound the Panel's path
// to it. After the upgrade the Panel runs from an unsigned build and decides
// by its path: the next start returns the rules, and the Panel manages
// applications again.
func TestUpgradeReturnsThePanelsRulesFromAPublisherMove(t *testing.T) {
	state := t.TempDir()
	first := testRights(t, state)
	actions := []string{ActionApplicationManage, ActionApplicationRead, ActionApplicationActivate}
	rules := []installationRule{{ActionApplicationManage, "account"}}
	if err := first.install(actions, rules); err != nil {
		t.Fatal(err)
	}
	panel := rwire.Subject{Account: first.owner, Program: first.operators[1]}
	first.permitOperatorsOnRegistration(t.Context(), func(err error) { t.Error(err) })("opencode")
	if err := first.policy.Set(panel, ActionApplicationActivate, "app:blocked", false); err != nil {
		t.Fatal(err)
	}
	first.policy.Close()
	publisherMove(t, first.path, panel, "publisher:Open Source Developer;Open Source Developer Example;LV;;/OpenAbstractions Panel;Abstraction Panel.exe")

	upgraded := testRights(t, state)
	t.Cleanup(upgraded.policy.Close)
	if d := upgraded.policy.Decide(panel, ActionApplicationManage, "account"); d.Outcome == rwire.DecisionOutcomePermitted {
		t.Fatalf("the seeded state already permits the Panel: %+v", d)
	}
	if err := upgraded.install(actions, rules); err != nil {
		t.Fatal(err)
	}
	if d := upgraded.policy.Decide(panel, ActionApplicationManage, "account"); d.Outcome != rwire.DecisionOutcomePermitted {
		t.Fatalf("the upgraded Panel cannot manage applications: %+v", d)
	}
	check := func(when string) {
		t.Helper()
		for _, action := range []string{ActionApplicationRead, ActionApplicationActivate} {
			if d := upgraded.policy.Decide(panel, action, "app:opencode"); d.Outcome != rwire.DecisionOutcomePermitted {
				t.Errorf("%s the upgraded Panel lost %s on a registered application: %+v", when, action, d)
			}
		}
		if r := upgraded.policy.ReadRule(panel, ActionApplicationActivate, "app:blocked"); r.Outcome != rwire.RuleReadOutcomeFound || r.Record == nil || r.Record.Rule.Permit {
			t.Errorf("%s the person's Block is gone: %+v", when, r)
		}
	}
	check("after the start")
	if err := upgraded.permitRegisteredApplications(t.Context(), []string{"opencode", "blocked"}); err != nil {
		t.Fatal(err)
	}
	check("after the registration pass")
}

// publisherMove rewrites the decision state at path as a 0.9.0 publisher
// move left it: path's non-meta rules belong to publisher, and a binding
// records the move. The bytes stay in the state's canonical encoding.
func publisherMove(t *testing.T, path string, panel rwire.Subject, publisher string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var top struct {
		Rules []json.RawMessage `json:"rules"`
	}
	if err := json.Unmarshal(raw, &top); err != nil {
		t.Fatal(err)
	}
	oldRules, _ := json.Marshal(top.Rules)
	program, _ := json.Marshal(panel.Program)
	target, _ := json.Marshal(publisher)
	type row struct {
		Subject  rwire.Subject `json:"subject"`
		Action   string        `json:"action"`
		Resource string        `json:"resource"`
	}
	key := func(m json.RawMessage) string {
		var r row
		if err := json.Unmarshal(m, &r); err != nil {
			t.Fatal(err)
		}
		return r.Subject.Account + "\x00" + r.Subject.Program + "\x00" + r.Action + "\x00" + r.Resource
	}
	moved := 0
	for i, m := range top.Rules {
		var r row
		if err := json.Unmarshal(m, &r); err != nil {
			t.Fatal(err)
		}
		if r.Subject == panel && !rights.IsMetaRule(r.Action, r.Resource) {
			top.Rules[i] = bytes.Replace(m, append([]byte(`"Program":`), program...), append([]byte(`"Program":`), target...), 1)
			moved++
		}
	}
	if moved == 0 {
		t.Fatalf("no Panel rule to move in %s", raw)
	}
	slices.SortFunc(top.Rules, func(a, b json.RawMessage) int { return strings.Compare(key(a), key(b)) })
	newRules, _ := json.Marshal(top.Rules)
	if bytes.Count(raw, oldRules) != 1 {
		t.Fatal("rules not found once in the state")
	}
	raw = bytes.Replace(raw, oldRules, newRules, 1)
	binding := []byte(`[{"account":` + string(mustJSON(t, panel.Account)) + `,"program":` + string(program) + `,"publisher":` + string(target) +
		`,"root":` + string(mustJSON(t, filepath.Dir(panel.Program))) + `,"at":"2026-12-01T00:00:00.000Z"}]`)
	field := append([]byte(`,"publisher_bindings":`), binding...)
	at := len(raw) - 1
	for _, next := range []string{`,"image_pins":`, `,"audit_head":`} {
		if i := bytes.Index(raw, []byte(next)); i >= 0 {
			at = i
			break
		}
	}
	raw = append(raw[:at:at], append(field, raw[at:]...)...)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
