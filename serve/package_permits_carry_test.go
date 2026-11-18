//go:build oa_identitytest

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/identitytest"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// Codex's Connect permits, saved under two former version folders of its
// Store package, follow the update to the package address at the next start:
// the later answer stands with its receipt and slots, no path rule of
// codex.exe remains, and a codex.exe process is allowed without a question.
func TestCodexPermitsFollowTheStoreUpdate(t *testing.T) {
	const (
		family    = "OpenAI.Codex_2p2nqsd0c76g0"
		installed = "OpenAI.Codex_26.1218.14179.0_x64__2p2nqsd0c76g0"
		first     = "OpenAI.Codex_26.1212.5555.0_x64__2p2nqsd0c76g0"
		second    = "OpenAI.Codex_26.1215.5372.0_x64__2p2nqsd0c76g0"
		receipt1  = "787ad48a0000000000000000000000000000000000000000"
		receipt2  = "e706daee0000000000000000000000000000000000000000"
	)
	relative := filepath.Join("app", "resources", "codex.exe")
	packages, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	packages = filepath.Join(packages, "WindowsApps")
	folder := filepath.Join(packages, installed)
	program := filepath.Join(folder, relative)
	if err := os.MkdirAll(filepath.Dir(program), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(program, []byte("MZ codex"), 0o600); err != nil {
		t.Fatal(err)
	}
	peer := identitytest.New(t, identitytest.Facts{Path: program, Package: installed, PackageRoot: folder})[0]
	saved := openPackageProgram
	t.Cleanup(func() { openPackageProgram = saved })
	openPackageProgram = func(_ context.Context, asked, rel string) (heldPackageProgram, error) {
		if asked != family || rel != relative {
			return nil, os.ErrNotExist
		}
		f, err := os.Open(program)
		if err != nil {
			return nil, err
		}
		return heldFixtureProgram{f}, nil
	}

	options, _ := isolatedRuntime(t)
	fixture := configuredRights(t, options.stateDir)
	owner := fixture.self().Account
	targets := [][2]string{
		{"abstraction.logging/history.read", "abstraction.logging/runtime"},
		{"abstraction.resource/hold", "card:0"},
		{"abstraction.resource/hold", "memory"},
	}
	if err := fixture.policy.RegisterActions([]string{targets[0][0], targets[1][0]}); err != nil {
		t.Fatal(err)
	}
	connect := func(full, receipt string, at time.Time) {
		former := filepath.Join(packages, full, relative)
		fixture.policy.Clock = func() time.Time { return at }
		var rules []rwire.PolicyRule
		var programs []rights.ConnectProgram
		for _, target := range targets {
			rules = append(rules, rwire.PolicyRule{Subject: rwire.Subject{Account: owner, Program: former}, Action: target[0], Resource: target[1], Permit: true})
			programs = append(programs, rights.ConnectProgram{Path: former})
		}
		if _, err := fixture.policy.WriteConnectRules(t.Context(), "codex", receipt, rules, programs, fixture.self(), false, t.Context().Err, nil); err != nil {
			t.Fatal(err)
		}
	}
	// The 19 December rules stand beside the Connect of 20 December with
	// the earlier Connect's receipt, as they do in a rights file written by
	// an earlier Connect.
	fixture.policy.Clock = func() time.Time { return time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC) }
	for _, target := range targets {
		if err := fixture.policy.Set(rwire.Subject{Account: owner, Program: filepath.Join(packages, first, relative)}, target[0], target[1], true); err != nil {
			t.Fatal(err)
		}
	}
	connect(second, receipt2, time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC))
	slots := connectSlotsOf(t, fixture.path, receipt2)
	fixture.policy.Clock = nil
	fixture.close()
	markEarlierConnect(t, fixture.path, time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC), "codex/"+receipt1)

	r, err := composeRightsBeforeLoad(t.Context(), options)
	closeRightsAtCleanup(t, r)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.close)
	stored := storedRulesOf(t, r.path)
	var carried []storedRule
	for _, rule := range stored {
		if strings.HasSuffix(strings.ToLower(rule.Subject.Program), "codex.exe") {
			t.Fatalf("a path rule of codex.exe remains: %+v", rule)
		}
		if rule.Subject.Program == identity.PackagedProgramPrefix+family {
			carried = append(carried, rule)
		}
	}
	if len(carried) != len(targets) {
		t.Fatalf("%d rules name the package, want %d: %+v", len(carried), len(targets), stored)
	}
	for _, rule := range carried {
		if rule.Connect != "codex/"+receipt2 || rule.ConnectSlot != slots[rule.Action+" "+rule.Resource] {
			t.Fatalf("the later answer did not stand with its receipt and slot: %+v, slots %v", rule, slots)
		}
	}
	address, err := identity.SubjectProgram(peer, identity.ProofBound)
	if err != nil {
		t.Fatal(err)
	}
	subject := rwire.Subject{Account: owner, Program: address}
	if subject.Program != identity.PackagedProgramPrefix+family {
		t.Fatalf("the codex.exe process is named %q", subject.Program)
	}
	if d := r.policy.Decide(subject, "abstraction.resource/hold", "card:0"); d.Outcome != rwire.DecisionOutcomePermitted {
		t.Fatalf("the codex.exe process was not allowed to hold card:0: %+v", d)
	}
}

type heldFixtureProgram struct{ f *os.File }

func (h heldFixtureProgram) Program() string { return h.f.Name() }
func (h heldFixtureProgram) File() *os.File  { return h.f }
func (h heldFixtureProgram) Close() error    { return h.f.Close() }

type storedRule struct {
	Subject     rwire.Subject `json:"subject"`
	Action      string        `json:"action"`
	Resource    string        `json:"resource"`
	Permit      bool          `json:"permit"`
	Connect     string        `json:"connect"`
	ConnectSlot uint8         `json:"connect_slot"`
}

// markEarlierConnect gives the rules set at the instant at in the rights
// file at path the provenance of the Connect source, with slots in file
// order, in the file's own field order.
func markEarlierConnect(t *testing.T, path string, at time.Time, source string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	stamp := `"set_at":"` + at.UTC().Format("2006-01-02T15:04:05.000Z") + `"}`
	parts := strings.Split(string(data), stamp)
	if len(parts) < 2 {
		t.Fatal("no rule set at the earlier Connect")
	}
	var out strings.Builder
	for i, part := range parts {
		out.WriteString(part)
		if i < len(parts)-1 {
			fmt.Fprintf(&out, `%s,"why":"connect","connect":%q,"connect_slot":%d}`, strings.TrimSuffix(stamp, "}"), source, i+1)
		}
	}
	if err := os.WriteFile(path, []byte(out.String()), 0o600); err != nil {
		t.Fatal(err)
	}
}

// storedRulesOf reads the rules of the rights file at path.
func storedRulesOf(t *testing.T, path string) []storedRule {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Rules []storedRule `json:"rules"`
	}
	if err := json.Unmarshal(data, &f); err != nil {
		t.Fatal(err)
	}
	return f.Rules
}

// connectSlotsOf maps each target of one receipt's rules to its slot.
func connectSlotsOf(t *testing.T, path, receipt string) map[string]uint8 {
	t.Helper()
	slots := map[string]uint8{}
	for _, rule := range storedRulesOf(t, path) {
		if strings.HasSuffix(rule.Connect, receipt) {
			slots[rule.Action+" "+rule.Resource] = rule.ConnectSlot
		}
	}
	return slots
}

// Every reason the runtime records on a rule it writes itself reads as
// written in rights, so a person's answer always stands over it.
func TestRuntimeReasonsReadAsWritten(t *testing.T) {
	for _, why := range []string{adminConnectWhy, receiveUpgradeWhy, engineCheckWhy, installMovedWhy, installedIntegrationHostWhy,
		installedWithPackageWhy, installedByAdministratorWhy, installedInAccountWhy, providerAddWhy, enginePackageTakeoverWhy,
		keptHoldWhy, agentHostCarriedWhy, registeredPanelWhy, registeredSelfWhy, registeredApplicationWhy, hostAddWhy,
		credentialStoreWhy, hostedApplyStartWhy, receiveElevatedWhy, installationWhy, setupChatWhy, startTranslationWhy, rights.CarryWhy} {
		if !rights.WrittenWhy(why) {
			t.Errorf("rights reads %q as the person's", why)
		}
	}
	for _, why := range []string{selfRegisteredWhy, "removed by the person from OpenAbstractions", "asked at first use", ""} {
		if rights.WrittenWhy(why) {
			t.Errorf("rights reads the person's %q as written", why)
		}
	}
}
