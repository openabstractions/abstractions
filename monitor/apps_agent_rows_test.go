package main

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	wire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
)

// The chooser on Permissions, Credentials and Models, the search and
// Selection list a helper and the app the runtime names as its host as one
// row: the host's program and its own registered title, and the helper's
// page. A helper the runtime names no host for keeps its own row, and a
// connection read that fails leaves every row as it is.
func TestChooserShowsOneRowForHelperAndHost(t *testing.T) {
	saved := appStatesObserver
	t.Cleanup(func() { appStatesObserver = saved })
	fail := false
	appStatesObserver = func(context.Context) (observeAppStates, error) {
		return func(string, int64) (applications.ApplicationConnectionPage, error) {
			if fail {
				return applications.ApplicationConnectionPage{Outcome: applications.OutcomeUnavailable, Reason: "fixture"}, nil
			}
			return applications.ApplicationConnectionPage{Outcome: applications.OutcomePage, Cursor: "c", Applications: []applications.ApplicationConnection{
				{Application: "drafts", Title: "Drafts"},
				{Application: "drafts-helper", Title: "OpenAbstractions for Drafts", Host: "drafts"},
				{Application: "lone-helper", Title: "OpenAbstractions for Lone"},
			}}, nil
		}, nil
	}
	rows := func() []appsRegistration {
		return mergeAgentHostRows(t.Context(), []appsRegistration{
			{Name: "drafts-helper", Program: `C:\helper\drafts-helper.exe`, Title: "OpenAbstractions for Drafts", Role: "application"},
			{Name: "drafts", Program: `C:\Drafts\Drafts.exe`, Title: "Drafts", Role: "application"},
			{Name: "lone-helper", Program: `C:\helper\lone-helper.exe`, Title: "OpenAbstractions for Lone", Role: "application"},
		}, func(appsRegistration, appsRegistration) bool { return true })
	}
	got := rows()
	if len(got) != 2 || got[0].Name != "drafts-helper" || got[0].Program != `C:\Drafts\Drafts.exe` || got[0].Title != "Drafts" ||
		got[1].Name != "lone-helper" || got[1].Title != "OpenAbstractions for Lone" {
		t.Fatalf("joined rows: %+v", got)
	}
	fail = true
	if got := rows(); len(got) != 3 {
		t.Fatalf("a failed connection read joined rows: %+v", got)
	}
}

// On a page that shows permissions, a helper and its host holding the same
// answers are one row, and a permission picked there is saved for both
// programs. A Block the person gave one of them shows the two rows, and a
// pick on the host's row leaves the helper's Block as it is.
func TestJoinedRowWritesBothProgramsWhileTheirAnswersAgree(t *testing.T) {
	own(t)
	var allow, outage atomic.Bool
	allow.Store(true)
	policy := panelRightsRuntime(t, &allow, &outage)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	const account = "pair-account"
	host := wire.Subject{Account: account, Program: filepath.Clean(exe)}
	helper := wire.Subject{Account: account, Program: filepath.Join(filepath.Dir(host.Program), "drafts-helper.exe")}
	savedPairs, savedHosts := agentPairsOf, agentHostsOf
	t.Cleanup(func() { agentPairsOf, agentHostsOf = savedPairs, savedHosts })
	agentPairsOf = func(context.Context) []agentPair { return []agentPair{{helper: helper.Program, host: host.Program}} }
	agentHostsOf = func(context.Context) map[string]string { return map[string]string{"drafts-helper": "drafts"} }
	h := (&servicePanel{}).handler("test-key")
	revision := func() string {
		r := panelRequest(t, h, "/rights?cursor=", nil)
		return decodePanel[wire.PolicyPage](t, r.Code, r.Body.Bytes()).Revision
	}
	pick := func(program, resource string, permit bool) {
		t.Helper()
		r := panelRequest(t, h, "/rights", rightsEdit{Edit: "set", Revision: revision(), Account: account, Program: program, Action: panelRightsAction, Resource: resource, Permit: permit})
		if got := decodePanel[wire.PolicyEdit](t, r.Code, r.Body.Bytes()); got.Outcome != wire.PolicyEditOutcomeApplied {
			t.Fatalf("pick on %s: %+v", program, got)
		}
	}
	decide := func(s wire.Subject, resource string) string {
		return policy.Decide(s, panelRightsAction, resource).Outcome.String()
	}
	rows := func() int {
		return len(mergeAgentHostRows(t.Context(), []appsRegistration{
			{Name: "drafts-helper", Program: helper.Program, Title: "OpenAbstractions for Drafts", Role: "application"},
			{Name: "drafts", Program: host.Program, Title: "Drafts", Role: "application"},
		}, func(a, b appsRegistration) bool {
			return pairAgrees(t.Context(), account, agentPair{helper: a.Program, host: b.Program})
		}))
	}
	if n := rows(); n != 1 {
		t.Fatalf("no rules: %d rows", n)
	}
	pick(host.Program, "sha256:one", true)
	if decide(host, "sha256:one") != "permitted" || decide(helper, "sha256:one") != "permitted" {
		t.Fatalf("a pick on the joined row: host %s, helper %s", decide(host, "sha256:one"), decide(helper, "sha256:one"))
	}
	if n := rows(); n != 1 {
		t.Fatalf("equal rules: %d rows", n)
	}
	pick(helper.Program, "sha256:two", false)
	if n := rows(); n != 2 {
		t.Fatalf("a Block on the helper: %d rows", n)
	}
	pick(host.Program, "sha256:two", true)
	if decide(host, "sha256:two") != "permitted" || decide(helper, "sha256:two") != "denied" {
		t.Fatalf("a pick on the host's own row: host %s, helper %s", decide(host, "sha256:two"), decide(helper, "sha256:two"))
	}
}
