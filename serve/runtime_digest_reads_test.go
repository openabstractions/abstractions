package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
)

// An update starts from the policy file an earlier build wrote: installed
// content.read rules on twelve model digests for the runtime and the Panel.
// The first start writes operator.read, revokes every installed digest read,
// keeps the person's own digest rule, asks nothing and leaves its marker. A
// second start revokes nothing.
func TestUpdateWithdrawsInstalledDigestReads(t *testing.T) {
	probe := testRights(t, t.TempDir())
	operators := probe.operators
	probe.close()

	state := t.TempDir()
	fixture, err := os.ReadFile(filepath.Join("testdata", "digest-reads-update", "decisions.json"))
	if err != nil {
		t.Fatal(err)
	}
	quote := func(s string) string { b, _ := json.Marshal(s); return strings.Trim(string(b), `"`) }
	owner := probe.owner
	written := strings.NewReplacer("{OWNER}", quote(owner), "{RUNTIME}", quote(operators[0]), "{PANEL}", quote(operators[1])).Replace(string(fixture))
	if err := os.MkdirAll(filepath.Join(state, "rights"), 0o700); err != nil {
		t.Fatal(err)
	}
	// The file keeps its rules in subject order; the placeholders' real
	// paths sort differently, so the rules are put back in that order.
	var file struct {
		Order   json.RawMessage   `json:"order"`
		Profile string            `json:"profile"`
		Actions json.RawMessage   `json:"actions"`
		Rules   []json.RawMessage `json:"rules"`
	}
	if err := json.Unmarshal([]byte(written), &file); err != nil {
		t.Fatal(err)
	}
	ruleKey := func(raw json.RawMessage) string {
		var rule struct {
			Subject  struct{ Account, Program string } `json:"subject"`
			Action   string                            `json:"action"`
			Resource string                            `json:"resource"`
		}
		if err := json.Unmarshal(raw, &rule); err != nil {
			t.Fatal(err)
		}
		return rule.Subject.Account + "\x00" + rule.Subject.Program + "\x00" + rule.Action + "\x00" + rule.Resource
	}
	sort.Slice(file.Rules, func(i, j int) bool { return ruleKey(file.Rules[i]) < ruleKey(file.Rules[j]) })
	sorted, err := json.Marshal(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, "rights", "decisions.json"), sorted, 0o600); err != nil {
		t.Fatal(err)
	}
	r := testRights(t, state)
	t.Cleanup(r.close)
	var asked []string
	r.firstUse = func(_ context.Context, _ rwire.Subject, _ func() asks.Publisher, action, resource string) string {
		asked = append(asked, action+" "+resource)
		return "question"
	}
	installed := digestReads(t, r)
	if len(installed) != 24 {
		t.Fatalf("the earlier build's file holds %d digest reads, want 24: %v", len(installed), installed)
	}

	// The person allowed the Panel one model file of their own.
	panel := rwire.Subject{Account: r.owner, Program: r.operators[1]}
	own := "sha256:" + strings.Repeat("e", 64)
	permit := true
	existing := r.policy.ReadRule(panel, contentReadAction, own)
	if edit, err := r.policy.ChangeRule(existing.Revision, panel, contentReadAction, own,
		rights.RuleEdit{Permit: &permit, By: panel, Why: "person"}, func() error { return nil }); err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatalf("the person's rule: %+v %v", edit, err)
	}

	gate := storageservice.Policy(func(context.Context, *identity.Peer, string) error { return nil })
	options := host.Options{StorageInventoryPolicy: gate, StorageOperatorPolicy: gate}
	start := func() {
		t.Helper()
		if err := r.install([]string{contentReadAction, inventoryReadAction, storageservice.OperatorReadAction}, installationRules(options, nil)); err != nil {
			t.Fatal(err)
		}
		if err := r.withdrawInstalledDigestReads(options); err != nil {
			t.Fatal(err)
		}
	}
	// A start whose installation did not write operator.read revokes
	// nothing and leaves no marker: the next start tries again.
	if err := r.withdrawInstalledDigestReads(options); err != nil {
		t.Fatal(err)
	}
	if left := digestReads(t, r); len(left) != 25 {
		t.Fatalf("without operator.read the pass changed the digest reads: %d left", len(left))
	}
	if _, err := os.Stat(filepath.Join(state, "rights", digestReadsWithdrawn)); err == nil {
		t.Fatal("the pass left its marker without operator.read")
	}
	start()
	if left := digestReads(t, r); len(left) != 1 || left[0] != panel.Program+" "+own {
		t.Fatalf("after the first start the digest reads are %v, want only the person's", left)
	}
	if d := r.decide(context.Background(), panel, storageservice.OperatorReadAction, storageservice.OperatorResource); d.Outcome != rwire.DecisionOutcomePermitted {
		t.Fatalf("the Panel's operator.read: %s", d.Outcome)
	}
	if _, err := os.Stat(filepath.Join(state, "rights", digestReadsWithdrawn)); err != nil {
		t.Fatalf("the pass left no marker: %v", err)
	}
	if len(asked) != 0 {
		t.Fatalf("the withdrawal asked %v", asked)
	}

	// A second start revokes nothing, even a rule the runtime wrote since.
	again := "sha256:" + strings.Repeat("d", 64)
	if err := r.setRuleOnce(panel, installationRule{contentReadAction, again}, installationWhy); err != nil {
		t.Fatal(err)
	}
	start()
	if left := digestReads(t, r); len(left) != 2 {
		t.Fatalf("the second start changed the digest reads: %v", left)
	}
}

// digestReads lists each content.read permit on a sha256: resource as
// "program resource".
func digestReads(t *testing.T, r *runtimeRights) []string {
	t.Helper()
	var out []string
	for _, rule := range installedRules(t, r) {
		if rule.Action == contentReadAction && rule.Permit && strings.HasPrefix(rule.Resource, "sha256:") {
			out = append(out, rule.Subject.Program+" "+rule.Resource)
		}
	}
	return out
}
