//go:build windows

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	"github.com/openabstractions/abstraction-asks/go/abstraction/asks/presenter"
	configwire "github.com/openabstractions/abstraction-config/go/abstraction/config"
	credentials "github.com/openabstractions/abstraction-credentials/go"
	credwire "github.com/openabstractions/abstraction-credentials/go/abstraction/credentials/api"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	mwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/machines"
	"github.com/openabstractions/abstraction-facade/go/client"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	"github.com/openabstractions/abstraction-identity/listen"
	inference "github.com/openabstractions/abstraction-inference/go"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	jobwire "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
	"github.com/openabstractions/abstraction-provider-kit/go/box"
	"github.com/openabstractions/abstraction-provider-kit/go/sandbox"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	storagecontent "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
)

// TestBoxEndpointSetIsTheApplicationSet pins box admission ruling §3
// condition 1: the runtime's box admission and its application endpoints are
// one list in code. configureRuntimeAppSandbox holds admission for exactly the
// endpoints runtimeAppEndpoints names while it runs, releases every one, and
// holds none of the runtime's other listeners: its retired compatibility
// aliases and an unconfigured name beside its own.
func TestBoxEndpointSetIsTheApplicationSet(t *testing.T) {
	state := t.TempDir()
	endpoint := `\\.\pipe\oa-box-set-` + filepath.Base(state)
	options := runtimeFlags{endpoint: endpoint, logEndpoint: endpoint + "-logging", configEndpoint: endpoint + "-config", jobEndpoint: endpoint + "-jobs", stateDir: state}
	app, err := runtimeAppEndpoints(options)
	if err != nil {
		t.Fatal(err)
	}
	held := func(name string) bool {
		t.Helper()
		probe, err := listen.OpenAdmission([]string{name}, nil)
		if err == nil {
			probe.Close()
			return false
		}
		if !strings.Contains(err.Error(), "already configured") {
			t.Fatalf("admission probe for %s: %v", name, err)
		}
		return true
	}
	release, err := configureRuntimeAppSandbox(options)
	if err != nil {
		t.Fatal(err)
	}
	released := false
	t.Cleanup(func() {
		if !released {
			if err := release(); err != nil {
				t.Error(err)
			}
		}
	})
	for _, name := range app {
		if !held(name) {
			t.Errorf("application endpoint %s is not box-admitted", name)
		}
	}
	others := []string{endpoint + "-unconfigured", endpoint + "-operator"}
	for _, alias := range retiredRuntimeAliases() {
		others = append(others, alias.endpoint)
	}
	for _, name := range others {
		if slices.Contains(app, name) {
			continue
		}
		if held(name) {
			t.Errorf("runtime endpoint %s outside the application set is box-admitted", name)
		}
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
	released = true
	for _, name := range app {
		if held(name) {
			t.Errorf("application endpoint %s stays admitted after release", name)
		}
	}
}

// The boxed operator probe is this test binary started by 'openabstractions
// run' in a box. It calls one verb of every operator contract at the
// endpoint the test resolved for it and records the outcome word.
const (
	boxOperatorMode      = "OA_BOX_OPERATOR_MODE"
	boxOperatorEndpoints = "OA_BOX_OPERATOR_ENDPOINTS"
	boxOperatorOut       = "OA_BOX_OPERATOR_OUT"
)

func init() {
	if os.Getenv(boxOperatorMode) == "operators" {
		os.Exit(boxOperatorProbe())
	}
}

// boxOperatorCall is one row: the contract, and the call the probe makes on
// it through a client bound to the contract's endpoint.
type boxOperatorCall struct {
	contract string
	call     func(listen.FrameClient) (string, error)
}

// boxOperatorVia names, for a contract the runtime serves on another
// contract's pipe without a resolver candidate of its own, the contract the
// test resolves to find that pipe.
var boxOperatorVia = map[string]string{applicationsOperatorContract: "abstraction.facade/applications@3"}

func boxOperatorCalls() map[string]boxOperatorCall {
	digest := "sha256:" + strings.Repeat("0", 64)
	return map[string]boxOperatorCall{
		"rights operator@1 ListPolicy": {client.RightsOperatorContract, func(c listen.FrameClient) (string, error) {
			r, err := rwire.NewAuthorizationOperatorClient(c).ListPolicy("", 1)
			return r.Outcome.String(), err
		}},
		"rights operator@1 ListCompiledDefaults": {client.RightsOperatorContract, func(c listen.FrameClient) (string, error) {
			r, err := rwire.NewAuthorizationOperatorClient(c).ListCompiledDefaults()
			return r.Outcome.String(), err
		}},
		"rights operator@2 ListSelectorRules": {client.RightsOperatorV2Contract, func(c listen.FrameClient) (string, error) {
			r, err := rwire.NewSelectorAuthorizationOperatorClient(c).ListSelectorRules("", 1)
			return r.Outcome.String(), err
		}},
		"asks operator@1 ListQuestions": {client.AsksOperatorContract, func(c listen.FrameClient) (string, error) {
			r, err := asks.NewQuestionOperatorClient(c).ListQuestions("", 1)
			return r.Outcome.String(), err
		}},
		"asks notification-operator@1 ListNotifications": {client.AsksNotificationOperatorContract, func(c listen.FrameClient) (string, error) {
			r, err := asks.NewNotificationOperatorClient(c).ListNotifications("", 1)
			return r.Outcome.String(), err
		}},
		"asks permission-operator@1 ListPermissions": {client.AsksPermissionOperatorContract, func(c listen.FrameClient) (string, error) {
			r, err := asks.NewPermissionOperatorClient(c).ListPermissions("", 1)
			return r.Outcome.String(), err
		}},
		"asks responder@1 ListAnswerable": {client.AsksResponderContract, func(c listen.FrameClient) (string, error) {
			r, err := asks.NewQuestionResponderClient(c).ListAnswerable("", 1)
			return r.Outcome.String(), err
		}},
		"asks presenter@1 Claim": {"abstraction.asks/presenter@1", func(c listen.FrameClient) (string, error) {
			r, err := presenter.NewPresenterClient(c).Claim("box-probe")
			return r.Outcome.String(), err
		}},
		"inference operator@1 Hosts": {client.InferenceOperatorContract, func(c listen.FrameClient) (string, error) {
			r, err := iwire.NewOperatorClient(c).Hosts()
			return r.Outcome.String(), err
		}},
		"inference selection-operator@2 ReadAccountDefault": {client.InferenceSelectionOperatorV2Contract, func(c listen.FrameClient) (string, error) {
			r, err := iwire.NewSelectionOperatorV2Client(c).ReadAccountDefault("oa-chat-default")
			return r.Outcome.String(), err
		}},
		"job operator@1 ListAccountWork": {client.JobOperatorContract, func(c listen.FrameClient) (string, error) {
			r, err := jobwire.NewJobOperatorClient(c).ListAccountWork("", 1)
			return r.Outcome.String(), err
		}},
		"applications operator@1 ExpectConnect": {applicationsOperatorContract, func(c listen.FrameClient) (string, error) {
			r, err := applications.NewApplicationsOperatorClient(c).ExpectConnect(applications.ConnectExpectation{Application: "box-probe", Program: `C:\box-probe.exe`, SHA256: strings.Repeat("a", 64)})
			return r.Outcome.String(), err
		}},
		// No app, agent or box sets or reads an app's box state; only the
		// person does (box-by-declaration ruling 2026-11-23).
		"applications operator@1 SetBox": {applicationsOperatorContract, func(c listen.FrameClient) (string, error) {
			r, err := applications.NewApplicationsOperatorClient(c).SetBox("opencode", false)
			return r.Outcome.String(), err
		}},
		"applications operator@1 ReadBox": {applicationsOperatorContract, func(c listen.FrameClient) (string, error) {
			r, err := applications.NewApplicationsOperatorClient(c).ReadBox("opencode")
			return r.Outcome.String(), err
		}},
		"applications@2 Remove": {client.ApplicationsV2Contract, func(c listen.FrameClient) (string, error) {
			r, err := wire.NewApplicationsClient(c).Remove("box-probe-absent")
			return r.Outcome.String(), err
		}},
		"registry@2 Declarations": {client.RegistryV2Contract, func(c listen.FrameClient) (string, error) {
			r, err := wire.NewRegistryV2Client(c).Declarations()
			return r.Outcome.String(), err
		}},
		"machines@1 List": {client.MachinesContract, func(c listen.FrameClient) (string, error) {
			r, err := mwire.NewMachineControlClient(c).List("", 1)
			return r.Outcome.String(), err
		}},
		"config editor@1 ReplaceUser": {client.ConfigEditorContract, func(c listen.FrameClient) (string, error) {
			r, err := configwire.NewConfigEditorClient(c).ReplaceUser("box-probe", configwire.UserSettings{Off: map[string]string{}})
			return r.Outcome.String(), err
		}},
		"config editor@2 ReplaceUser": {"abstraction.config/editor@2", func(c listen.FrameClient) (string, error) {
			r, err := configwire.NewConfigEditorV2Client(c).ReplaceUser(strings.Repeat("a", 64), []configwire.Change{{Key: "messages_start_notes", Set: &configwire.Value{Kind: configwire.ValueKindBoolean, Boolean: true}}})
			return r.Outcome.String(), err
		}},
		"credentials holder@1 List": {client.CredentialsHolderContract, func(c listen.FrameClient) (string, error) {
			r, err := credwire.NewHolderClient(c).List("", 1)
			return r.Outcome.String(), err
		}},
		"storage content-remover@1 Remove": {"abstraction.storage/content-remover@1", func(c listen.FrameClient) (string, error) {
			r, err := storagecontent.NewContentRemoverClient(c).Remove(digest)
			return r.Outcome.String(), err
		}},
		// A program's own selection policies stay its own (INF-R1): the
		// box reads them, so selection-operator@2 is no actor's door there.
		"inference selection-operator@2 ReadEffective (own)": {client.InferenceSelectionOperatorV2Contract, func(c listen.FrameClient) (string, error) {
			r, err := iwire.NewSelectionOperatorV2Client(c).ReadEffective("box-probe")
			return r.Outcome.String(), err
		}},
	}
}

func boxOperatorProbe() int {
	var endpoints map[string]string
	if err := json.Unmarshal([]byte(os.Getenv(boxOperatorEndpoints)), &endpoints); err != nil {
		return 2
	}
	seen := map[string]string{}
	for row, c := range boxOperatorCalls() {
		endpoint, ok := endpoints[c.contract]
		if !ok {
			continue
		}
		outcome, err := c.call(listen.FrameClient{Endpoint: endpoint, Server: fixtureServer(endpoint), Timeout: 20 * time.Second, MaxFrame: listen.DefaultMaxFrame})
		if err != nil {
			outcome = "error: " + err.Error()
		}
		seen[row] = outcome
	}
	data, err := json.Marshal(seen)
	if err != nil {
		return 3
	}
	if err := os.WriteFile(os.Getenv(boxOperatorOut), data, 0o600); err != nil {
		return 4
	}
	return 0
}

// TestBoxedCallerIsRefusedEveryOperatorVerb runs one boxed program against a
// real isolated runtime and calls a verb of every operator contract the
// runtime serves on its box-admitted endpoints (box admission ruling §3
// condition 2). The person first gives every box of the app, box:<app>, a
// rule for each verb's own action; each verb still refuses the box, since a
// box is never an actor (rights RIGHTS-B1). The box keeps its own selection
// policies.
func TestBoxedCallerIsRefusedEveryOperatorVerb(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on this transport")
	}
	const app = "box-operator-probe"
	options, _ := isolatedRuntime(t)
	ctx, cancel := context.WithCancel(context.Background())
	ready, done := make(chan struct{}), make(chan error, 1)
	go func() { done <- runRuntimeReady(ctx, options, func() error { close(ready); return nil }) }()
	select {
	case <-ready:
	case err := <-done:
		cancel()
		t.Fatalf("runtime startup: %v", err)
	case <-testWait(t):
		cancel()
		t.Fatal("runtime not ready by the test's deadline")
	}
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-testWait(t):
			t.Error("runtime did not drain")
		}
	})
	admitted, err := runtimeAppEndpoints(options)
	if err != nil {
		t.Fatal(err)
	}

	call, stop := context.WithTimeout(ctx, runtimeWait)
	defer stop()
	machine := client.NewVerified(options.endpoint, runtimeExpectation(t))
	for _, rule := range [][2]string{
		{host.JobInventoryAction, host.JobResource},
		{host.ConfigEditAction, host.ConfigEditResource},
		{inference.ActionHostManage, credentials.ResourceAccount},
		{inference.ActionSelectionManageFor, credentials.ResourceAccount},
		{ActionProviderManage, credentials.ResourceAccount},
		{ActionApplicationManage, credentials.ResourceAccount},
		{credentials.ActionRead, credentials.ResourceAccount},
	} {
		setBoxAppRule(t, call, machine, app, rule[0], rule[1])
	}

	// Each contract's endpoint, as the runtime resolves it for its operator.
	endpoints := map[string]string{}
	for row, c := range boxOperatorCalls() {
		resolved := c.contract
		if via, ok := boxOperatorVia[c.contract]; ok {
			resolved = via
		}
		binding, err := machine.ResolveService(call, resolved, local)
		if err != nil {
			t.Logf("%s: not served by this runtime (%v)", row, err)
			continue
		}
		endpoint := binding.Reference().Endpoint
		if !slices.Contains(admitted, endpoint) {
			t.Fatalf("%s is served at %s, outside the box-admitted endpoints %v", c.contract, endpoint, admitted)
		}
		endpoints[c.contract] = endpoint
	}
	raw, err := json.Marshal(endpoints)
	if err != nil {
		t.Fatal(err)
	}

	base := t.TempDir()
	bin, workspace := filepath.Join(base, "bin"), filepath.Join(base, "ws")
	for _, dir := range []string{bin, workspace} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	program := copyTestBinaryTo(t, bin, "box-operator-probe")
	b, err := box.Locate(filepath.Join(options.stateDir, "boxes"), app, workspace)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := sandbox.DeleteProfile(b.Profile); err != nil {
			t.Error(err)
		}
	})
	out := filepath.Join(workspace, "operators.json")
	for name, value := range map[string]string{boxOperatorMode: "operators", boxOperatorEndpoints: string(raw), boxOperatorOut: out} {
		t.Setenv(name, value)
	}
	args := []string{app, workspace, "--program", program, "--state-dir", options.stateDir}
	for _, name := range []string{boxOperatorMode, boxOperatorEndpoints, boxOperatorOut} {
		args = append(args, "--env", name)
	}
	var stdout, diag bytes.Buffer
	if err := runCommand(args, &stdout, &diag); err != nil {
		t.Fatalf("run the boxed probe: %v\n%s", err, diag.String())
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("the boxed probe wrote no result: %v\n%s", err, diag.String())
	}
	var seen map[string]string
	if err := json.Unmarshal(data, &seen); err != nil {
		t.Fatalf("probe result %q: %v", data, err)
	}
	want := map[string]string{"config editor@2 ReplaceUser": "not_permitted", "inference selection-operator@2 ReadEffective (own)": "unknown"}
	for row, c := range boxOperatorCalls() {
		if _, served := endpoints[c.contract]; !served {
			continue
		}
		expected := want[row]
		if expected == "" {
			expected = "forbidden"
		}
		if seen[row] != expected {
			t.Errorf("%s from a box = %q, want %q", row, seen[row], expected)
		}
	}
}
