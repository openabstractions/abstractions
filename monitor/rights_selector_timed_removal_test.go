package main

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	credentials "github.com/openabstractions/abstraction-credentials/go"
	wire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// A typed Allow and a bundle saved with an expiry before architect ruling
// 31(b) keep that expiry in the Panel's list, and the Panel still removes
// them: Remove on the typed rule and Remove on the bundle's remaining rules.
// The rules are seeded through the native selector operator, since the Panel
// itself no longer saves a timed Allow.
func TestServicePanelRemovesTimedTypedAndBundleAllows(t *testing.T) {
	own(t)
	var allow, outage atomic.Bool
	allow.Store(true)
	panelSelectorRuntime(t, &allow, &outage)
	h := (&servicePanel{}).handler("test-key")
	target := rightsSubject(exploreSelf())
	list := func() policyPageView {
		r := panelRequest(t, h, "/rights?cursor=", nil)
		return decodePanel[policyPageView](t, r.Code, r.Body.Bytes())
	}
	edit := func(e rightsEdit) selectorEditView {
		r := panelRequest(t, h, "/rights", e)
		return decodePanel[selectorEditView](t, r.Code, r.Body.Bytes())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	operator, err := panelMachine().ResolveRightsOperatorV2(ctx, exploreLocal)
	if err != nil {
		t.Fatal(err)
	}
	use := wire.PermissionKey{Action: credentials.ActionApply, ResourceProfile: credentials.ScopedUseResourceProfile}
	typed, err := operator.SetSelectorRuleContext(ctx, list().Revision, wire.SelectorRule{Subject: target,
		Selection: wire.PermissionSelection{Permission: use, Selector: wire.ResourceSelector{Kind: wire.ResourceSelectorKindAll}}, Permit: true}, time.Hour, "saved before ruling 31")
	if err != nil || typed.Outcome != wire.PolicyEditOutcomeApplied {
		t.Fatalf("seed timed typed Allow %+v %v", typed, err)
	}
	alpha, err := credentials.PrepareCredentialTarget("alpha")
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := operator.ApplyBundleContext(ctx, typed.Revision, target, credentials.FullControlBundle, wire.ResourceSelector{Kind: wire.ResourceSelectorKindOne, Target: alpha}, time.Hour, "saved before ruling 31")
	if err != nil || bundle.Outcome != wire.PolicyEditOutcomeApplied || bundle.BundleOrigin == nil {
		t.Fatalf("seed timed bundle %+v %v", bundle, err)
	}
	page := list()
	if len(page.Rules) != 7 {
		t.Fatalf("seeded rules %+v", page.Rules)
	}
	for _, rule := range page.Rules {
		if !rule.Permit || rule.Expires == "" || rule.Expired {
			t.Fatalf("a seeded timed Allow lost its expiry in the list %+v", rule)
		}
	}
	removeAll := rightsEdit{Edit: "revoke", Revision: page.Revision, Account: target.Account, Program: target.Program,
		Action: use.Action, ResourceProfile: use.ResourceProfile, Scope: "all"}
	removed := edit(removeAll)
	if removed.Outcome != "applied" {
		t.Fatalf("remove the timed typed Allow %+v", removed)
	}
	gone := edit(rightsEdit{Edit: "remove_bundle", Revision: removed.Revision, Account: target.Account, Program: target.Program, BundleOriginID: bundle.BundleOrigin.ID})
	if gone.Outcome != "applied" {
		t.Fatalf("remove the timed bundle %+v", gone)
	}
	if left := list().Rules; len(left) != 0 {
		t.Fatalf("rules left after removal %+v", left)
	}
}
