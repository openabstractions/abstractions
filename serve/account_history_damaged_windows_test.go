//go:build windows

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-identity/go/privatedir/privatetest"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// The same account after 0.9.0 and then the build of 29 December (.48,
// 5cc2f86cd3) started on it: the second update keeps what the first kept.
func TestAccountHistoryAfter48AgentsPermissionsAndApps(t *testing.T) {
	accountHistoryAgents(t, "after-48-agents")
}

// stoppedRecords is every record the stopped runtime with log file out
// kept, one line each with its attributes.
func stoppedRecords(t *testing.T, out string) string {
	t.Helper()
	records, err := stoppedRuntimeRecords(out)
	if err != nil {
		t.Fatalf("runtime records %s: %v", out, err)
	}
	var lines []string
	for _, r := range records {
		line := r.Msg
		for k, v := range r.Attrs {
			line += " " + k + "=" + v
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

// One record of each kind is damaged in turn. The runtime starts, the
// history's other records stay as they were, nothing is asked, and one log
// line names the damaged record. The state folder, and the runtime's log in
// it, belong to the case and stay after the runtime has stopped.
func TestAccountHistory090DamagedRecordOfEachKind(t *testing.T) {
	for _, c := range []struct {
		history, file string
		// names are words of which the log line names at least one.
		names []string
		check func(t *testing.T, a *accountHistory)
	}{
		{"agents", "applications/descriptors.json", []string{"descriptors"}, accountHistoryRuleKept},
		{"agents", "applications/self-registered.json", []string{"self-registered", "self registered"}, accountHistoryRuleKept},
		{"agents", "applications-v3/registrations/*.json", []string{"applications"}, accountHistoryRuleKept},
		{"agents", "asks/application.json", []string{"asks", "question"}, accountHistoryRuleKept},
		{"agents", "rights/decisions.json", []string{"rights", "decisions"}, func(*testing.T, *accountHistory) {}},
		{"paired", "pairing/state.json", []string{"pairing", "paired"}, accountHistoryKeyKept},
	} {
		t.Run(strings.ReplaceAll(c.file, "/", "_"), func(t *testing.T) {
			var damaged string
			owned, err := fileid.Resolve(t.Context(), fileid.Self, privatetest.Dir(t), fileid.Options{})
			if err != nil {
				t.Fatal(err)
			}
			state := filepath.Join(owned.Path(), "private")
			t.Run("start", func(t *testing.T) {
				a := startAccountHistoryIn(t, state, c.history, func(o *runtimeFlags) {
					files, _ := filepath.Glob(filepath.Join(state, filepath.FromSlash(c.file)))
					for _, f := range files {
						if filepath.Base(f) == "index.json" {
							continue
						}
						damaged = f
						if err := os.WriteFile(f, []byte("{\"damaged"), 0o600); err != nil {
							t.Fatal(err)
						}
						break
					}
					if damaged == "" {
						t.Fatalf("no %s in the history", c.file)
					}
				})
				c.check(t, a)
				a.noQuestion(t)
			})
			records := stoppedRecords(t, filepath.Join(state, "logging", "records.jsonl"))
			named := false
			for _, word := range append([]string{filepath.Base(damaged)}, c.names...) {
				named = named || strings.Contains(records, word)
			}
			if !named {
				t.Errorf("no log line names the damaged %s:\n%s", c.file, records)
			}
		})
	}
}

// accountHistoryRuleKept checks the saved permission and the allowed agents.
func accountHistoryRuleKept(t *testing.T, a *accountHistory) {
	t.Helper()
	operator, err := a.machine.ResolveRightsOperator(t.Context(), local)
	if err != nil {
		t.Fatal(err)
	}
	rule, err := operator.ReadRuleContext(t.Context(), rights.Subject{Account: a.self.Account, Program: a.program("oa-claude-integration")}, ActionApplicationMessage, "app:oa-codex-integration")
	if err != nil || rule.Record == nil || rule.Record.Why != "Claude asks Codex for reviews" {
		t.Errorf("the saved permission: %+v %v", rule, err)
	}
}

// accountHistoryAgentsKept checks the apps the directory lists.
func accountHistoryAgentsKept(t *testing.T, a *accountHistory) {
	t.Helper()
	listed := map[string]bool{}
	for _, e := range a.h.directory.observe(t.Context(), a.self, "", 0).Applications {
		listed[e.Descriptor.Name] = true
	}
	for _, name := range []string{"oa-claude-integration", "oa-codex-integration", "oa-opencode-integration", "readded-app"} {
		if !listed[name] {
			t.Errorf("%s is no longer listed (listed %v)", name, listed)
		}
	}
}

// accountHistoryKeyKept checks the saved key.
func accountHistoryKeyKept(t *testing.T, a *accountHistory) {
	t.Helper()
	out, diag, err := runCredentialsWithRuntimeProof(t, "", "list", "--json", "--endpoint", a.options.endpoint)
	if err != nil || !strings.Contains(out, "history-key") {
		t.Errorf("the saved key: %v\n%s%s", err, out, diag)
	}
}
