package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	credentials "github.com/openabstractions/abstraction-credentials/go"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	inference "github.com/openabstractions/abstraction-inference/go"
	resourceservice "github.com/openabstractions/abstraction-resource/go/service"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	router "github.com/openabstractions/abstraction-router/go"
	routerservice "github.com/openabstractions/abstraction-router/go/service"
)

func TestInstallationMarkerPreservesHistoricReceiptRecords(t *testing.T) {
	first := appliedRule{filepath.Join(t.TempDir(), "first.exe"), ActionApplicationRead, "app:first"}
	second := appliedRule{filepath.Join(t.TempDir(), "second.exe"), ActionApplicationActivate, "app:second"}
	config := appliedRule{first.Program, host.ConfigKeyReadAction, "fixture"}
	removed := configRemovedRule{Rule: config, Revision: "fixture-revision"}
	for _, current := range []bool{false, true} {
		r := &runtimeRights{marker: filepath.Join(t.TempDir(), defaultsMarkerFile)}
		var before []byte
		var err error
		want := defaultsMarker{Profile: defaultsMarkerProfile, Applied: []appliedRule{first}}
		if !current {
			before, err = markerBytes(map[appliedRule]bool{first: true})
		} else {
			want.Applied = append(want.Applied, automaticPermissionAdoption)
			want.ConfigRemoved, want.ProviderConfig = []configRemovedRule{removed}, []appliedRule{config}
			// A compact record in a different member order has the same
			// complete values as the runtime's indented writer.
			before, err = json.Marshal(map[string]any{
				"profile": want.Profile, "applied": want.Applied,
				"config_removed": want.ConfigRemoved, "provider_config": want.ProviderConfig,
			})
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(r.marker, before, 0600); err != nil {
			t.Fatal(err)
		}
		if started, err := r.startMarker(); err != nil || !slices.Equal(started.Applied, want.Applied) {
			t.Fatalf("historic start: %+v %v", started, err)
		}
		if err := r.writeMarkerContext(t.Context(), defaultsMarker{Applied: []appliedRule{second}}); err != nil {
			t.Fatal(err)
		}
		got, err := r.readMarker()
		if err != nil || got.Profile != want.Profile || len(got.Applied) != len(want.Applied)+1 ||
			!slices.Contains(got.Applied, first) || !slices.Contains(got.Applied, second) ||
			slices.Contains(got.Applied, automaticPermissionAdoption) != current ||
			!slices.Equal(got.ConfigRemoved, want.ConfigRemoved) || !slices.Equal(got.ProviderConfig, want.ProviderConfig) {
			t.Fatalf("the merge lost a receipt: %+v %v", got, err)
		}
	}
}

func TestInstallationMarkerMergePreservesUnrecognizedMetadata(t *testing.T) {
	r := &runtimeRights{marker: filepath.Join(t.TempDir(), defaultsMarkerFile)}
	before, err := json.Marshal(map[string]any{"profile": defaultsMarkerProfile, "applied": []appliedRule{}, "fixture_metadata": "keep"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(r.marker, before, 0600); err != nil {
		t.Fatal(err)
	}
	rule := appliedRule{filepath.Join(t.TempDir(), "fixture.exe"), ActionApplicationRead, "app:fixture"}
	var invalid invalidMarkerError
	if _, err := r.decodeMarker(before); !errors.As(err, &invalid) {
		t.Fatalf("unrecognized metadata qualified a receipt read: %v", err)
	}
	if err := r.writeMarkerContext(t.Context(), defaultsMarker{Applied: []appliedRule{rule}}); !errors.As(err, &invalid) {
		t.Fatalf("unrecognized metadata qualified a receipt merge: %v", err)
	}
	if err := r.markConfigRemoved(rule, "fixture-revision", "", "older-fixture-revision"); err == nil {
		t.Fatal("unrecognized metadata qualified a configuration receipt write")
	}
	after, err := os.ReadFile(r.marker)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("unrecognized record changed: %v", err)
	}
}

// testRights composes the runtime's rights in a fresh state directory, with the
// test executable and an installed Panel beside it as operator programs.
func testRights(t *testing.T, state string) *runtimeRights {
	t.Helper()
	options, _ := isolatedRuntime(t)
	options.stateDir = state
	r, err := composeRights(options)
	closeRightsAtCleanup(t, r)
	if err != nil {
		t.Fatal(err)
	}
	panel := filepath.Join(filepath.Dir(r.operators[0]), "Abstraction Panel")
	if runtime.GOOS == "windows" {
		panel += ".exe"
	}
	r.operators = []string{r.operators[0], panel}
	return r
}

func installedRules(t *testing.T, r *runtimeRights) []rwire.PolicyRule {
	t.Helper()
	snapshot, err := r.policy.OperatorSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	return snapshot.Rules
}

// policyChangedOutside reads the policy file after the test wrote, moved or
// removed it as another process would, and returns CheckState's result.
// Decisions use the held state until the hold's folder notification is read,
// and under load that notification arrives after the change returns.
// CheckState reads the file at once, as the runtime's recovery watch does
// after its own notice of the change.
func policyChangedOutside(t *testing.T, policy *rights.DecisionPolicy) error {
	t.Helper()
	return policy.CheckState(t.Context())
}

func readMarker(t *testing.T, r *runtimeRights) defaultsMarker {
	t.Helper()
	marker, err := r.readMarker()
	if err != nil || marker.Profile != defaultsMarkerProfile {
		t.Fatalf("marker %+v %v", marker, err)
	}
	return marker
}

func TestFailedInstallationKeepsPolicyFileRequired(t *testing.T) {
	r := testRights(t, t.TempDir())
	r.configure(&host.Options{OnError: func(err error) { t.Error(err) }}, nil)
	valid := installationRule{host.ConfigEditAction, host.ConfigEditResource}
	// A refused rule leaves the others standing (ruling 2026-12-22 §1.5 item 1).
	if err := r.install(nil, []installationRule{valid, {"invalid action", "account"}}); err != nil {
		t.Fatalf("a refused later rule stopped the installation: %v", err)
	}
	for _, rule := range installedRules(t, r) {
		if rule.Action == "invalid action" {
			t.Fatalf("the refused rule was written: %+v", rule)
		}
	}
	subject := rwire.Subject{Account: r.owner, Program: r.operators[0]}
	if decision := r.policy.Decide(subject, valid.Action, valid.Resource); decision.Outcome != rwire.DecisionOutcomePermitted {
		t.Fatalf("partial installation lost its completed rule: %+v", decision)
	}
	if err := os.Rename(r.path, r.path+".moved"); err != nil {
		t.Fatal(err)
	}
	if err := policyChangedOutside(t, r.policy); !errors.Is(err, rights.ErrDecisionStateMissing) {
		t.Fatalf("the moved policy file read as %v", err)
	}
	if decision := r.policy.Decide(subject, valid.Action, valid.Resource); decision.Outcome != rwire.DecisionOutcomeUnavailable {
		t.Fatalf("missing policy after failed installation: %+v", decision)
	}
	if err := r.policy.Set(subject, valid.Action, valid.Resource, true); !errors.Is(err, rights.ErrDecisionStateMissing) {
		t.Fatalf("partial installation recreated a removed policy: %v", err)
	}
}

// A fresh state gets one installation rule per operator program and rule, each
// recorded with its provenance and in the marker. A revoked rule stays revoked
// across a restart; an action seeded later adds only its own rules and leaves a
// rule the person already set as it is. A removed policy file is an outage.
func TestInstallationRulesAndTheDefaultsMarker(t *testing.T) {
	state := t.TempDir()
	r := testRights(t, state)
	exe, panel := r.operators[0], r.operators[1]
	r.configure(&host.Options{OnError: func(err error) { t.Error(err) }}, nil)
	rules := []installationRule{{host.ConfigEditAction, host.ConfigEditResource}, {host.LogHistoryAction, host.LogHistoryResource}}
	if err := r.install(nil, rules); err != nil {
		t.Fatal(err)
	}
	if got := installedRules(t, r); len(got) != 4 {
		t.Fatalf("fresh state: %d rules %+v, want 4", len(got), got)
	}
	for _, program := range r.operators {
		for _, rule := range rules {
			read := r.policy.ReadRule(rwire.Subject{Account: r.owner, Program: program}, rule.Action, rule.Resource)
			if read.Outcome != rwire.RuleReadOutcomeFound || !read.Record.Rule.Permit || read.Record.Why != installationWhy ||
				read.Record.SetBy != r.self() || read.Record.Expires != "" || read.Record.SetAt == "" {
				t.Fatalf("installation rule %s for %s: %+v %+v", rule.Action, program, read, read.Record)
			}
		}
	}
	if marker := readMarker(t, r); len(marker.Applied) != 4 {
		t.Fatalf("marker %+v", marker)
	}
	if !r.policy.StateRequired {
		t.Fatal("an installed policy file is not required")
	}

	panelSubject := rwire.Subject{Account: r.owner, Program: panel}
	if err := r.policy.Revoke(panelSubject, host.ConfigEditAction, host.ConfigEditResource); err != nil {
		t.Fatal(err)
	}
	restarted := testRights(t, state)
	restarted.configure(&host.Options{OnError: func(err error) { t.Error(err) }}, nil)
	if err := restarted.install(nil, rules); err != nil {
		t.Fatal(err)
	}
	if read := restarted.policy.ReadRule(panelSubject, host.ConfigEditAction, host.ConfigEditResource); read.Outcome != rwire.RuleReadOutcomeUnknown {
		t.Fatalf("a revoked rule came back after a restart: %+v", read)
	}
	if got := installedRules(t, restarted); len(got) != 3 {
		t.Fatalf("after restart: %d rules, want 3", len(got))
	}

	// A new action: the Panel already holds a deny the person set, the runtime
	// gets the installation permit, and nothing else changes.
	seeded := append(slices.Clone(rules), installationRule{host.ModelLookupAction, "hf"})
	if err := restarted.policy.Set(panelSubject, host.ModelLookupAction, "hf", false); err != nil {
		t.Fatal(err)
	}
	upgraded := testRights(t, state)
	upgraded.configure(&host.Options{OnError: func(err error) { t.Error(err) }}, nil)
	if err := upgraded.install(nil, seeded); err != nil {
		t.Fatal(err)
	}
	if read := upgraded.policy.ReadRule(rwire.Subject{Account: r.owner, Program: exe}, host.ModelLookupAction, "hf"); read.Outcome != rwire.RuleReadOutcomeFound || read.Record.Why != installationWhy {
		t.Fatalf("new action rule for the runtime: %+v", read)
	}
	if read := upgraded.policy.ReadRule(panelSubject, host.ModelLookupAction, "hf"); read.Outcome != rwire.RuleReadOutcomeFound || read.Record.Rule.Permit {
		t.Fatalf("the person's deny was replaced: %+v", read)
	}
	if read := upgraded.policy.ReadRule(panelSubject, host.ConfigEditAction, host.ConfigEditResource); read.Outcome != rwire.RuleReadOutcomeUnknown {
		t.Fatalf("an upgrade restored a revoked rule: %+v", read)
	}
	if got := installedRules(t, upgraded); len(got) != 5 {
		t.Fatalf("after a new action: %d rules, want 5", len(got))
	}
	if marker := readMarker(t, upgraded); len(marker.Applied) != 6 {
		t.Fatalf("marker after a new action: %+v", marker)
	}

	if err := os.Rename(upgraded.path, upgraded.path+".moved"); err != nil {
		t.Fatal(err)
	}
	if err := policyChangedOutside(t, upgraded.policy); !errors.Is(err, rights.ErrDecisionStateMissing) {
		t.Fatalf("the moved policy file read as %v", err)
	}
	if d := upgraded.policy.Decide(rwire.Subject{Account: r.owner, Program: exe}, host.ModelLookupAction, "hf"); d.Outcome != rwire.DecisionOutcomeUnavailable {
		t.Fatalf("removed policy file: %+v", d)
	}
}

func TestInstallationKeepsItsRulesWhenActionCatalogueIsFull(t *testing.T) {
	state := t.TempDir()
	prior := testRights(t, state)
	covered, err := prior.policy.Catalogue()
	if err != nil {
		t.Fatal(err)
	}
	var appActions []string
	for i := len(covered); i < rights.MaxDecisionActions; i++ {
		appActions = append(appActions, fmt.Sprintf("x14-fixture/action%02d", i))
	}
	if err := prior.policy.RegisterActions(appActions); err != nil {
		t.Fatal(err)
	}
	blocked := appActions[len(appActions)-1]
	subject := rwire.Subject{Account: prior.owner, Program: prior.operators[0]}
	if err := prior.policy.Set(subject, blocked, "account", false); err != nil {
		t.Fatal(err)
	}

	upgraded := testRights(t, state)
	const installationAction = "abstraction.storage/borrow"
	const laterAction = "x14-fixture/later-installation"
	model := "model:sha256:" + strings.Repeat("a", 64)
	opts := host.Options{OnError: func(err error) { t.Error(err) }}
	if err := upgraded.configure(&opts, []string{installationAction}); err != nil {
		t.Fatal(err)
	}
	actions := append(slices.Clone(opts.RightsActions), laterAction)
	rules := []installationRule{{installationAction, model}, {laterAction, "account"}}
	if err := upgraded.installContext(t.Context(), actions, rules); err != nil {
		t.Fatal(err)
	}
	if got := upgraded.policy.Decide(subject, installationAction, model); got.Outcome != rwire.DecisionOutcomePermitted {
		t.Fatalf("the reserved action did not get its installation rule: %+v", got)
	}
	// No count of actions bounds the catalogue: an installation action
	// beyond a full page of app actions still gets its rule.
	if got := upgraded.policy.Decide(subject, laterAction, "account"); got.Outcome != rwire.DecisionOutcomePermitted {
		t.Fatalf("the later installation action did not get its rule: %+v", got)
	}
	reopened, err := rights.LoadDecisionPolicy(upgraded.path, append(slices.Clone(rwire.ResourceActions), installationAction))
	closePolicyAtCleanup(t, reopened)
	if err != nil {
		t.Fatal(err)
	}
	if got := reopened.Decide(subject, blocked, "account"); got.Outcome != rwire.DecisionOutcomeDenied {
		t.Fatalf("loading after seed growth lost the stored Block: %+v", got)
	}
	snapshot, err := reopened.OperatorSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	page := reopened.OperatorPageCatalogue(snapshot.Catalog, snapshot.Rules)
	if len(page) != rights.MaxDecisionActions || !slices.Contains(page, installationAction) || !slices.Contains(page, blocked) {
		t.Fatalf("page did not name its rules' actions and the installation's within its bound: %v", page)
	}
}

// panelOperatorRules are the rules the Panel's eleven "Grant to this Panel"
// controls wrote for its own program before 0.4.0 (hostile critic A4). The
// Panel now holds them from installation and shows no such control.
var panelOperatorRules = []installationRule{
	{host.JobInventoryAction, host.JobResource},
	{host.JobCancelAction, host.JobResource},
	{host.ResourceTableReadAction, host.ResourceTableReadResource},
	{credentials.ActionManage, credentials.ResourceAccount},
	{credentials.ActionRead, credentials.ResourceAccount},
	{inference.ActionHostManage, credentials.ResourceAccount},
	{inference.ActionKeyIssue, credentials.ResourceAccount},
	{inference.ActionAuditRead, credentials.ResourceAccount},
	{inference.ActionSelectionManage, credentials.ResourceAccount},
	{inference.ActionSelectionManageFor, credentials.ResourceAccount},
	{ActionProviderManage, credentials.ResourceAccount},
	{routerservice.ActionInventory, routerservice.ResourceInventory},
	{ActionApplicationManage, credentials.ResourceAccount},
}

// Installation names no app (VISION 2026-10-06; default-policy D4): reading
// and starting an entry follow its registration.
func TestInstallationRulesNameNoApplication(t *testing.T) {
	o := host.Options{Applications: struct{ host.ApplicationsService }{}}
	for _, rule := range installationRules(o, nil) {
		if strings.HasPrefix(rule.Resource, "app:") {
			t.Fatalf("installation rule %s on %s names an app", rule.Action, rule.Resource)
		}
	}
}

// A fresh runtime that composes every service the Panel's pages use writes
// the Panel's operator rules once, as installation rules; a second start
// writes nothing.
func TestFreshRuntimeWritesThePanelOperatorRulesOnce(t *testing.T) {
	o := host.Options{JobRoot: t.TempDir(), Router: &router.Router{}, ResourceTable: &resourceservice.Table{},
		Credentials: struct{ host.CredentialsService }{}, Inference: struct{ host.InferenceService }{},
		Registry: struct{ host.RegistryService }{}, Applications: struct{ host.ApplicationsService }{}}
	rules := installationRules(o, nil)
	for _, want := range panelOperatorRules {
		if !slices.Contains(rules, want) {
			t.Fatalf("installation rules lack %s on %s", want.Action, want.Resource)
		}
	}
	actions := []string{}
	for _, rule := range rules {
		if !slices.Contains(actions, rule.Action) {
			actions = append(actions, rule.Action)
		}
	}
	state := t.TempDir()
	r := testRights(t, state)
	if err := r.install(actions, rules); err != nil {
		t.Fatal(err)
	}
	panel := rwire.Subject{Account: r.owner, Program: r.operators[1]}
	for _, want := range panelOperatorRules {
		read := r.policy.ReadRule(panel, want.Action, want.Resource)
		if read.Outcome != rwire.RuleReadOutcomeFound || !read.Record.Rule.Permit || read.Record.Why != installationWhy {
			t.Fatalf("Panel rule %s on %s: %+v", want.Action, want.Resource, read)
		}
	}
	first := installedRules(t, r)
	if len(first) != 2*len(rules) {
		t.Fatalf("fresh runtime wrote %d rules, want %d", len(first), 2*len(rules))
	}
	before, err := os.ReadFile(r.path)
	if err != nil {
		t.Fatal(err)
	}
	again := testRights(t, state)
	if err := again.install(actions, rules); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(again.path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatal("a second start rewrote the policy")
	}
}

// A policy file created before the marker holds the credentials rules the
// runtime granted at creation. Those count as received: a revoked one is not
// restored, and the other installation rules are added.
func TestInstallationRulesAfterAPolicyWithoutAMarker(t *testing.T) {
	state := t.TempDir()
	r := testRights(t, state)
	for _, action := range []string{credentials.ActionManage, credentials.ActionRead, credentials.ActionApply} {
		if err := r.policy.RegisterAction(action); err != nil {
			t.Fatal(err)
		}
	}
	exe := rwire.Subject{Account: r.owner, Program: r.operators[0]}
	if err := r.policy.Set(exe, credentials.ActionManage, credentials.ResourceAccount, true); err != nil {
		t.Fatal(err)
	}
	rules := []installationRule{{credentials.ActionManage, credentials.ResourceAccount}, {credentials.ActionRead, credentials.ResourceAccount}, {host.ConfigEditAction, host.ConfigEditResource}}
	r.configure(&host.Options{OnError: func(err error) { t.Error(err) }}, nil)
	if err := r.install(nil, rules); err != nil {
		t.Fatal(err)
	}
	if read := r.policy.ReadRule(exe, credentials.ActionRead, credentials.ResourceAccount); read.Outcome != rwire.RuleReadOutcomeUnknown {
		t.Fatalf("a credentials rule absent before the marker was written: %+v", read)
	}
	for _, program := range r.operators {
		if read := r.policy.ReadRule(rwire.Subject{Account: r.owner, Program: program}, host.ConfigEditAction, host.ConfigEditResource); read.Outcome != rwire.RuleReadOutcomeFound {
			t.Fatalf("config rule for %s: %+v", program, read)
		}
	}
}

// An installation that cannot make its marker (an I/O or lock failure)
// registers nothing, so no policy file appears without a marker: the next
// start would read such a file as one made before the marker and credit the
// credentials rules nobody wrote. Once the marker can be made, both rules
// are written.
func TestInstallationWithoutAMarkerCreatesNoPolicy(t *testing.T) {
	r := testRights(t, t.TempDir())
	if err := os.MkdirAll(r.marker, 0o700); err != nil {
		t.Fatal(err)
	}
	var reported error
	r.configure(&host.Options{OnError: func(err error) { reported = err }}, nil)
	if reported == nil {
		t.Fatal("configuration did not report the unavailable marker")
	}
	actions := []string{credentials.ActionManage, credentials.ActionRead}
	rules := []installationRule{{credentials.ActionManage, credentials.ResourceAccount}, {credentials.ActionRead, credentials.ResourceAccount}}
	if err := r.install(actions, rules); err == nil {
		t.Fatal("an installation whose marker is a folder succeeded")
	}
	if _, err := os.Stat(r.path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a policy file was created without a marker: %v", err)
	}
	if err := os.Remove(r.marker); err != nil {
		t.Fatal(err)
	}
	if err := r.install(actions, rules); err != nil {
		t.Fatal(err)
	}
	for _, program := range r.operators {
		for _, rule := range rules {
			read := r.policy.ReadRule(rwire.Subject{Account: r.owner, Program: program}, rule.Action, rule.Resource)
			if read.Outcome != rwire.RuleReadOutcomeFound || !read.Record.Rule.Permit || read.Record.Why != installationWhy {
				t.Fatalf("credentials rule %s for %s after the marker could be made: %+v", rule.Action, program, read)
			}
		}
	}
}

func TestFreshConfigurationPreservesInstallationGrants(t *testing.T) {
	r := testRights(t, t.TempDir())
	r.configure(&host.Options{OnError: func(err error) { t.Error(err) }}, nil)
	marker := readMarker(t, r)
	if len(marker.Applied) != 0 {
		t.Fatal("fresh configuration credited rules that were never installed")
	}
	actions := []string{credentials.ActionManage, credentials.ActionRead}
	rules := []installationRule{{credentials.ActionManage, credentials.ResourceAccount}, {credentials.ActionRead, credentials.ResourceAccount}}
	if err := r.install(actions, rules); err != nil {
		t.Fatal(err)
	}
	for _, program := range r.operators {
		for _, rule := range rules {
			subject := rwire.Subject{Account: r.owner, Program: program}
			read := r.policy.ReadRule(subject, rule.Action, rule.Resource)
			if read.Outcome != rwire.RuleReadOutcomeFound || !read.Record.Rule.Permit || read.Record.Why != installationWhy {
				t.Fatalf("configured installation did not write operator rule: %+v", read)
			}
		}
	}
}

func TestConfigurationPreservesInvalidInstallationMarker(t *testing.T) {
	r := testRights(t, t.TempDir())
	const invalid = "invalid-marker"
	if err := os.WriteFile(r.marker, []byte(invalid), 0o600); err != nil {
		t.Fatal(err)
	}
	r.configure(&host.Options{OnError: func(err error) { t.Error(err) }}, nil)
	if err := r.install([]string{credentials.ActionManage}, []installationRule{{credentials.ActionManage, credentials.ResourceAccount}}); err == nil {
		t.Fatal("invalid installation marker was accepted")
	}
	data, err := os.ReadFile(r.marker)
	if err != nil || string(data) != invalid {
		t.Fatal("invalid installation marker was replaced")
	}
	if read := r.policy.ReadRule(r.self(), credentials.ActionManage, credentials.ResourceAccount); read.Outcome != rwire.RuleReadOutcomeUnknown {
		t.Fatalf("invalid marker granted authority: %+v", read)
	}
}

func TestConcurrentConfigurationsPreserveInstallationGrants(t *testing.T) {
	state := t.TempDir()
	initializers := []*runtimeRights{testRights(t, state), testRights(t, state), testRights(t, state)}
	actions := []string{credentials.ActionManage, credentials.ActionRead}
	rules := []installationRule{{credentials.ActionManage, credentials.ResourceAccount}, {credentials.ActionRead, credentials.ResourceAccount}}
	var workers sync.WaitGroup
	errs := make(chan error, len(initializers))
	for _, r := range initializers {
		workers.Add(1)
		go func() {
			defer workers.Done()
			var configurationError error
			r.configure(&host.Options{OnError: func(err error) { configurationError = err }}, nil)
			if configurationError != nil {
				errs <- configurationError
				return
			}
			errs <- r.install(actions, rules)
		}()
	}
	workers.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if got := installedRules(t, initializers[0]); len(got) != len(initializers[0].operators)*len(rules) {
		t.Fatalf("concurrent configuration lost installation grants: %+v", got)
	}
}

// The marker only grows. A write from an installation that read the marker
// before another one recorded its rules keeps those rules: a lost entry would
// let a later start write again a rule the person revoked.
func TestDefaultsMarkerKeepsEveryRecordedRule(t *testing.T) {
	r := testRights(t, t.TempDir())
	if _, err := r.startMarker(); err != nil {
		t.Fatal(err)
	}
	first := appliedRule{r.operators[0], host.ConfigEditAction, host.ConfigEditResource}
	second := appliedRule{r.operators[1], host.LogHistoryAction, host.LogHistoryResource}
	if err := r.writeMarkerContext(t.Context(), defaultsMarker{Applied: []appliedRule{first}}); err != nil {
		t.Fatal(err)
	}
	if err := r.writeMarkerContext(t.Context(), defaultsMarker{Applied: []appliedRule{second}}); err != nil {
		t.Fatal(err)
	}
	if got := readMarker(t, r).Applied; len(got) != 2 || !slices.Contains(got, first) || !slices.Contains(got, second) {
		t.Fatalf("marker after two writes: %+v, want both rules", got)
	}
}

// Installations running at once on one state, as two runtime starts or a
// start beside a provider's installFor, write every rule exactly once and
// record every one in the marker. One installation's new policy file is
// never taken for a file made before the marker: the marker then credited
// credentials rules nobody wrote (Linux probe ce09e886, about one round in
// two), so the rounds repeat.
func TestConcurrentInstallationsWriteEachRuleOnce(t *testing.T) {
	// The rules name seeded actions, so installFor never waits on a
	// registration; the installations still register an action at once.
	rules := []installationRule{{host.ConfigEditAction, host.ConfigEditResource}, {host.LogHistoryAction, host.LogHistoryResource}}
	actions := []string{host.ResourceTableReadAction}
	for round := 0; round < 20; round++ {
		state := t.TempDir()
		installers := []*runtimeRights{testRights(t, state), testRights(t, state), testRights(t, state)}
		provider := filepath.Join(filepath.Dir(installers[0].operators[0]), "provider")
		if runtime.GOOS == "windows" {
			provider += ".exe"
		}
		var workers sync.WaitGroup
		errs := make(chan error, len(installers)+1)
		for _, r := range installers {
			workers.Add(1)
			go func() {
				defer workers.Done()
				errs <- r.install(actions, rules)
			}()
		}
		workers.Add(1)
		go func() {
			defer workers.Done()
			errs <- installers[0].installFor(context.Background(), []string{provider}, rules)
		}()
		workers.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatalf("round %d: %v", round, err)
			}
		}
		r := installers[0]
		programs := append(slices.Clone(r.operators), provider)
		got := installedRules(t, r)
		if len(got) != len(programs)*len(rules) {
			t.Fatalf("round %d: %d rules %+v, want %d", round, len(got), got, len(programs)*len(rules))
		}
		for _, installer := range installers {
			flushPendingReceipts(t, installer)
		}
		marker := readMarker(t, r)
		for _, program := range programs {
			for _, rule := range rules {
				read := r.policy.ReadRule(rwire.Subject{Account: r.owner, Program: program}, rule.Action, rule.Resource)
				if read.Outcome != rwire.RuleReadOutcomeFound || !read.Record.Rule.Permit || read.Record.Why != installationWhy {
					t.Fatalf("round %d: rule %s for %s: %+v", round, rule.Action, program, read)
				}
				if !slices.Contains(marker.Applied, appliedRule{program, rule.Action, rule.Resource}) {
					t.Fatalf("round %d: marker lacks %s for %s: %+v", round, rule.Action, program, marker.Applied)
				}
			}
		}
		if len(marker.Applied) != len(programs)*len(rules) {
			t.Fatalf("round %d: marker holds %d rules, want %d", round, len(marker.Applied), len(programs)*len(rules))
		}
	}
}

// flushPendingReceipts saves r's pending automatic permission receipts
// through the product's own flush, which a later pass or shutdown repeats
// after a save that missed its budget. The test's deadline ends the repeats.
func flushPendingReceipts(t *testing.T, r *runtimeRights) {
	t.Helper()
	ctx, cancel := testWaitContext(t, context.Background())
	defer cancel()
	for r.automaticReceipts.pending.Load() != nil {
		if err := r.flushAutomaticReceipts(ctx); err != nil && ctx.Err() != nil {
			t.Fatalf("pending receipts were not saved: %v", err)
		}
	}
}

// The shipped runtime installs its rules when it composes: the operator program
// holds the config edit rule with why "installation", and the marker exists.
func TestRuntimeWritesInstallationRules(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on this transport")
	}
	options, _ := credentialsRuntime(t)
	self := probeSelf()
	reply, err := runRightsCommand(t, "read", "--endpoint", options.endpoint, "--program", self.Program, "--action", host.ConfigEditAction, "--resource", host.ConfigEditResource)
	if err != nil || reply.Outcome != "found" || reply.Record == nil || reply.Record.Why != installationWhy || reply.Record.SetBy.Program != self.Program {
		t.Fatalf("installation rule %v %+v", err, reply)
	}
	marker, err := os.ReadFile(filepath.Join(options.stateDir, "rights", defaultsMarkerFile))
	if err != nil || !strings.Contains(string(marker), defaultsMarkerProfile) {
		t.Fatalf("marker %q %v", marker, err)
	}
}

// A fresh account's runtime writes its whole installation in one audited
// policy edit, so its start does not grow with the number of rules. One edit
// per rule took ten seconds of a fresh Sandbox start and, under load, kept the
// runtime from answering within the installed-product check's 30 s.
func TestFreshRuntimeWritesItsInstallationInOneEdit(t *testing.T) {
	options, _ := credentialsRuntime(t)
	audit, err := rights.VerifyAuditLog(rights.AuditPathFor(filepath.Join(options.stateDir, "rights", "decisions.json")))
	if err != nil {
		t.Fatal(err)
	}
	edits := map[string]int{}
	for _, entry := range audit.Entries {
		var rule struct {
			Why string `json:"why"`
		}
		if entry.Kind != "rule" || entry.Change != "added" || json.Unmarshal(entry.After, &rule) != nil || rule.Why != installationWhy {
			continue
		}
		edits[entry.State]++
	}
	if len(edits) != 1 {
		t.Fatalf("installation rules in %d edits, want every rule in one edit", len(edits))
	}
	for _, rules := range edits {
		if rules < 2 {
			t.Fatalf("the installation edit wrote %d rule(s)", rules)
		}
	}
}
