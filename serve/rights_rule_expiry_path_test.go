package main

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-facade/go/grants"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	rightsclient "github.com/openabstractions/abstraction-rights/go/client"
)

// TestRightsRuleExpiresAndNamesWhoSetIt grants an app a permission for a
// short time through the started runtime's rights operator, as the Panel
// does. The rule records who set it, when, why and until when; it decides
// for the app until then, and after it the app falls back to its defaults.
func TestRightsRuleExpiresAndNamesWhoSetIt(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	options, _ := isolatedRuntime(t)
	startRevokeRuntime(t, options)
	ctx, cancel := testWaitContext(t, context.Background())
	defer cancel()
	operator, err := client.NewVerified(options.endpoint, runtimeExpectation(t)).ResolveRightsOperator(ctx, local)
	if err != nil {
		t.Fatal(err)
	}
	app := rightsclient.Subject{Account: probeSelf().Account, Program: filepath.Join(t.TempDir(), "Picture Editor.exe")}
	rule := rightsclient.PolicyRule{Subject: app, Action: grants.NotificationPostAction, Resource: "account", Permit: true}
	const lifetime = 1500 * time.Millisecond
	page, err := operator.ListPolicyContext(ctx, "", 1)
	if err != nil || page.Revision == "" {
		t.Fatalf("policy revision: %+v %v", page, err)
	}
	edit, err := operator.SetRuleForContext(ctx, page.Revision, rule, lifetime, "for this session")
	if err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatalf("set: %+v %v", edit, err)
	}
	read, err := operator.ReadRuleContext(ctx, app, rule.Action, rule.Resource)
	if err != nil || read.Outcome != rwire.RuleReadOutcomeFound || read.Record == nil {
		t.Fatalf("read: %+v %v", read, err)
	}
	record := *read.Record
	if record.SetBy.Program != testProgram(t) || record.Why != "for this session" || record.SetAt == "" || record.Expires == "" {
		t.Fatalf("the rule's record %+v", record)
	}
	setAt, err1 := time.Parse(time.RFC3339Nano, record.SetAt)
	expires, err2 := time.Parse(time.RFC3339Nano, record.Expires)
	if err1 != nil || err2 != nil || expires.Sub(setAt) != lifetime {
		t.Fatalf("set at %s, expires %s", record.SetAt, record.Expires)
	}
	if d, err := operator.ExplainForContext(ctx, app, rule.Action, rule.Resource); err != nil || d.Outcome != rwire.DecisionOutcomePermitted || d.Source == nil || *d.Source != rwire.DecisionSourceOwnRule {
		t.Fatalf("before expiry: %+v %v", d, err)
	}
	timer := time.NewTimer(time.Until(expires))
	select {
	case <-timer.C:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	for {
		d, err := operator.ExplainForContext(ctx, app, rule.Action, rule.Resource)
		if err != nil {
			t.Fatal(err)
		}
		if d.Source == nil || *d.Source != rwire.DecisionSourceOwnRule {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("the rule still grants after its expiry %s", record.Expires)
		case <-time.After(lifetime / 10):
		}
	}
	if read, err := operator.ReadRuleContext(ctx, app, rule.Action, rule.Resource); err != nil || read.Outcome == rwire.RuleReadOutcomeFound {
		t.Fatalf("after expiry: %+v %v", read, err)
	}
}
