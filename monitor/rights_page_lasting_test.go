package main

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	facade "github.com/openabstractions/abstraction-facade/go"
	rightsclient "github.com/openabstractions/abstraction-rights/go/client"
)

// exactEditorJourney is what the page fixture's "exact" mode prints: the
// exact editor's preview and write, the rules listed after it, and the two
// removals.
type exactEditorJourney struct {
	Preview    string           `json:"preview"`
	Request    map[string]any   `json:"request"`
	Outcome    string           `json:"outcome"`
	Status     string           `json:"status"`
	ShownAfter string           `json:"shownAfter"`
	Removed    []string         `json:"removed"`
	Writes     []map[string]any `json:"writes"`
	Rules      []struct {
		Resource string `json:"resource"`
		Permit   bool   `json:"permit"`
		Expires  string `json:"expires"`
	} `json:"rules"`
}

// An Allow saved from the Permissions page's editor lasts until it is
// removed (architect ruling 31(b) of 2026-11-24). The page's own script runs
// against the real Panel handler and a real rights runtime. A timed Allow
// saved earlier keeps its expiry, the page shows its remaining time, and
// both rules are removed through the editor.
func TestRightsPageEditorSavesLastingAllow(t *testing.T) {
	own(t)
	var allow, outage atomic.Bool
	allow.Store(true)
	policy := panelRightsRuntime(t, &allow, &outage)
	if strings.Contains(rightsPage, `id="rights-ttl"`) || strings.Contains(rightsPage, "One hour") || strings.Contains(rightsPage, "Five minutes") {
		t.Fatal("the permission editor still offers a lifetime")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	operator, err := panelMachine().ResolveRightsOperator(ctx, facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		t.Fatal(err)
	}
	subject := rightsSubject(exploreSelf())
	h := (&servicePanel{}).handler("test-key")
	listed := func() policyPageView {
		r := panelRequest(t, h, "/rights?cursor=", nil)
		return decodePanel[policyPageView](t, r.Code, r.Body.Bytes())
	}
	seeded, err := operator.SetRuleForContext(ctx, listed().Revision, rightsclient.PolicyRule{Subject: subject, Action: panelRightsAction, Resource: "sha256:timed", Permit: true}, 24*time.Hour, "saved before ruling 31")
	if err != nil || seeded.Outcome.String() != "applied" {
		t.Fatalf("seed timed Allow %+v %v", seeded, err)
	}
	var timedExpires string
	for _, rule := range listed().Rules {
		if rule.Resource == "sha256:timed" {
			timedExpires = rule.Expires
		}
	}
	if timedExpires == "" {
		t.Fatal("the seeded rule lists no expiry")
	}

	report := runRightsPageMode(t, "exact")
	exact := report.Exact
	if exact == nil {
		t.Fatal("the page fixture reported no exact journey")
	}
	if strings.Contains(exact.Preview, "ifetime") || !strings.Contains(exact.Preview, "Allow ") {
		t.Fatalf("editor preview %q", exact.Preview)
	}
	if exact.Outcome != "applied" || exact.Request["edit"] != "set" || exact.Request["permit"] != true || exact.Request["resource"] != "sha256:lasting" {
		t.Fatalf("editor write %+v outcome %q status %q", exact.Request, exact.Outcome, exact.Status)
	}
	if _, timed := exact.Request["ttl_ms"]; timed {
		t.Fatalf("the editor sent a lifetime %+v", exact.Request)
	}
	var lasting, timed bool
	for _, rule := range exact.Rules {
		switch rule.Resource {
		case "sha256:lasting":
			lasting = rule.Permit && rule.Expires == ""
		case "sha256:timed":
			timed = rule.Permit && rule.Expires == timedExpires
		}
	}
	if !lasting || !timed {
		t.Fatalf("rules after the save %+v; the saved Allow must have no expiry and the timed Allow must keep %s", exact.Rules, timedExpires)
	}
	if strings.Contains(exact.ShownAfter, "Until removed") || !strings.Contains(exact.ShownAfter, "Until ") {
		t.Fatalf("the page must show only the timed rule's remaining time:\n%s", exact.ShownAfter)
	}
	for _, w := range exact.Writes {
		if _, timed := w["ttl_ms"]; timed && w["permit"] == true {
			t.Fatalf("the page wrote a timed Allow %+v", w)
		}
	}
	if len(exact.Removed) != 2 || exact.Removed[0] != "sha256:timed:revoke:applied" || exact.Removed[1] != "sha256:lasting:revoke:applied" {
		t.Fatalf("removal through the editor %v", exact.Removed)
	}
	for _, resource := range []string{"sha256:timed", "sha256:lasting"} {
		if got := policy.Decide(subject, panelRightsAction, resource).Outcome.String(); got != "not_granted" {
			t.Fatalf("%s after removal: %s", resource, got)
		}
	}
}
