package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	casapi "github.com/openabstractions/abstraction-cas/go/api"
	config "github.com/openabstractions/abstraction-config/go"
	wire "github.com/openabstractions/abstraction-config/go/abstraction/config"
	configservice "github.com/openabstractions/abstraction-config/go/service"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	"github.com/openabstractions/abstraction-identity/listen"
	rightswire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

const appKeyFixture = "fixture-panel-sections.mode"

// appKeyDirectory holds the enabled registration of fixture-panel-sections,
// whose kept Panel manifest declares the choice setting appKeyFixture.
func appKeyDirectory() *applicationDirectory {
	panel := registration.PanelManifest{Name: "fixture-panel-sections", Settings: []registration.SettingDeclaration{{
		Key: appKeyFixture, Kind: registration.SettingKindChoice, Description: "Mode", Choices: []string{"fast", "careful"}, DefaultText: "fast"}}}
	raw := registration.EncodePanelManifest(&panel)
	d := &applicationDirectory{}
	d.v3 = &applicationV3Registrations{entries: map[string]applicationV3Registration{"fixture-panel-sections": {State: "enabled"}},
		files: map[string]applicationV3ManifestFile{"fixture-panel-sections": {Panel: raw}}}
	return d
}

// serveAppKeyConfig is the runtime's config service as runtime.go composes
// it: the rights gate, configureRuntimeTypedConfig over d, and the operators'
// installation rules.
func serveAppKeyConfig(t *testing.T, rights *runtimeRights, d *applicationDirectory, state string) wire.FrameExchanger {
	t.Helper()
	options := host.Options{}
	gateByRights(&options, rights.decider())
	configureRuntimeTypedConfig(&options, &applicationsHost{directory: d}, rights, filepath.Join(state, "records.jsonl"))
	rights.configure(&options, nil)
	rules := installationRules(options, nil)
	var actions []string
	for _, rule := range rules {
		if !slices.Contains(actions, rule.Action) {
			actions = append(actions, rule.Action)
		}
	}
	if err := rights.install(actions, rules); err != nil {
		t.Fatal(err)
	}
	endpoint := listen.Endpoint(fmt.Sprintf("config-app-keys-%d-%d", os.Getpid(), endpointSeq.Add(1)))
	provider, err := configservice.ListenWithStore(endpoint, casapi.BoundedFileStore{MaxBytes: config.MaxUserFileBytes}, filepath.Join(state, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := provider.OmitMachineRung(); err != nil {
		t.Fatal(err)
	}
	if err := provider.EnableTypedConfig(options.ConfigTyped); err != nil {
		t.Fatal(err)
	}
	if err := provider.EnableEditPolicy(options.ConfigEditPolicy); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- provider.Serve(context.Background()) }()
	t.Cleanup(func() {
		provider.Close()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-testWait(t):
			t.Error("native config fixture did not stop")
		}
	})
	// Each call ends at the test's wait deadline.
	calls, endCalls := testWaitContext(t, context.Background())
	t.Cleanup(endCalls)
	return listen.FrameClient{Endpoint: endpoint, Server: fixtureServer(endpoint), MaxFrame: 1 << 20}.WithContext(calls)
}

// Ruling 2026-11-27 panel-declarations, ruling 1: the operator reads and
// writes a kept app's own setting by name through the runtime's wiring, and
// its read rule is an installation rule the person can revoke.
func TestConfigNativeOperatorReadsAndWritesAnAppKey(t *testing.T) {
	if runtime.GOOS == "darwin" {
		t.Skip("current native Program proof limitation")
	}
	state := t.TempDir()
	rights := testRights(t, state)
	transport := serveAppKeyConfig(t, rights, appKeyDirectory(), state)
	reader, editor := wire.NewConfigReaderV2Client(transport), wire.NewConfigEditorV2Client(transport)

	first, err := reader.Read([]string{appKeyFixture})
	if err != nil || first.Outcome != wire.ReadOutcomeRead || len(first.Entries) != 1 || first.Entries[0].Value.Choice != "fast" || first.Entries[0].Origin.State != wire.KeyState("default") {
		t.Fatal("the operator could not read an app key's default", first, err)
	}
	if rule := rights.policy.ReadRule(rights.self(), host.ConfigKeyReadAction, appKeyFixture); rule.Outcome != rightswire.RuleReadOutcomeFound || !rule.Record.Rule.Permit {
		t.Fatal("the operator's read of an app key wrote no exact rule", rule)
	}
	if !rights.configReadDefault(rights.self().Program, appKeyFixture) || rights.configReadDefault(rights.self().Program, "fixture-panel-sections.Mode") {
		t.Fatal("the operator default does not cover app keys by their spelling alone")
	}

	user, err := editor.ReadUser()
	if err != nil || user.Snapshot == nil {
		t.Fatal(user, err)
	}
	set, err := editor.ReplaceUser(user.Snapshot.Revision, []wire.Change{{Key: appKeyFixture, Set: &wire.Value{Kind: wire.ValueKindChoice, Choice: "careful"}}})
	if err != nil || set.Outcome != wire.ReplaceOutcomeApplied {
		t.Fatal("the operator could not write an app key", set, err)
	}
	read, err := reader.Read([]string{appKeyFixture})
	if err != nil || len(read.Entries) != 1 || read.Entries[0].Value.Choice != "careful" || read.Entries[0].Origin.Location != wire.LocationUser {
		t.Fatal("an app key written by the operator does not read back with origin user", read, err)
	}

	// The person revokes the operator's read; a later read writes no new rule.
	if err := rights.policy.Revoke(rights.self(), host.ConfigKeyReadAction, appKeyFixture); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		denied, err := reader.Read([]string{appKeyFixture})
		if err != nil || len(denied.Entries) != 0 || len(denied.Refused) != 1 || denied.Refused[0].Reason != wire.KeyRefusalReasonNotGranted {
			t.Fatal("a revoked operator read of an app key was admitted", denied, err)
		}
	}
}

// An app key read from a program that is no operator and that no
// registration designates is refused as not_granted with identity detail.
func TestConfigNativeUndesignatedProgramCannotReadAnAppKey(t *testing.T) {
	if runtime.GOOS == "darwin" {
		t.Skip("current native Program proof limitation")
	}
	state := t.TempDir()
	rights := testRights(t, state)
	self := rights.self()
	rights.operators = []string{filepath.Join(t.TempDir(), "Abstraction Runtime.exe")}
	transport := serveAppKeyConfig(t, rights, appKeyDirectory(), state)
	result, err := wire.NewConfigReaderV2Client(transport).Read([]string{appKeyFixture})
	if err != nil || result.Outcome != wire.ReadOutcomeRead || len(result.Entries) != 0 || len(result.Refused) != 1 {
		t.Fatal(result, err)
	}
	refused := result.Refused[0]
	if refused.Key != appKeyFixture || refused.Reason != wire.KeyRefusalReasonNotGranted || refused.Refusal == nil || refused.Refusal.Source != rightswire.RefusalSourceIdentity {
		t.Fatal("an undesignated program's read of an app key was not refused for its identity", refused)
	}
	if rule := rights.policy.ReadRule(self, host.ConfigKeyReadAction, appKeyFixture); rule.Outcome == rightswire.RuleReadOutcomeFound {
		t.Fatal("an undesignated program's read wrote a rule", rule)
	}
}

// An operator's read of a key spelled as an app setting that no kept
// registration declares writes no rule: invented keys cannot grow the rights
// record.
func TestConfigNativeOperatorReadOfAnUndeclaredKeyWritesNoRule(t *testing.T) {
	if runtime.GOOS == "darwin" {
		t.Skip("current native Program proof limitation")
	}
	state := t.TempDir()
	rights := testRights(t, state)
	transport := serveAppKeyConfig(t, rights, appKeyDirectory(), state)
	invented := "fixture-panel-sections.invented"
	result, err := wire.NewConfigReaderV2Client(transport).Read([]string{invented, "nobody-here.mode"})
	if err != nil || len(result.Entries) != 0 || len(result.Refused) != 2 {
		t.Fatal(result, err)
	}
	for _, key := range []string{invented, "nobody-here.mode"} {
		if rule := rights.policy.ReadRule(rights.self(), host.ConfigKeyReadAction, key); rule.Outcome == rightswire.RuleReadOutcomeFound {
			t.Fatalf("the operator's read of the undeclared %s wrote a rule", key)
		}
	}
}
