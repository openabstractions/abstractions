package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/grants"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	rights "github.com/openabstractions/abstraction-rights/go"
	wire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// modelHostsRegistry declares engine packages with their model profiles,
// each with the runtime's product standing.
type modelHostsRegistry struct{ hosts map[string][]string }

func (r modelHostsRegistry) Declarations() (fwire.DeclarationList, error) {
	list := fwire.DeclarationList{Outcome: fwire.DeclarationListOutcomePage, Revision: "providers-v2:r", Declarations: []fwire.DeclarationState{}}
	for _, name := range []string{"modelhost", "pytorch-image", "pytorch-video", "clipper"} {
		resources := []string{"card:0"}
		for _, profile := range r.hosts[name] {
			resources = append(resources, "profile:"+profile)
		}
		list.Declarations = append(list.Declarations, fwire.DeclarationState{
			Declaration: fwire.Declaration{Name: name, Program: modelHostProgram(name), Arguments: []string{}, Endpoint: name + "-v1",
				Transport: fwire.DeclarationTransportNative, Contracts: []string{"abstraction.inference/chat@1"}, Activation: fwire.ActivationOnDemand,
				Role: fwire.DeclarationRoleProvider, Resources: resources},
			DeclaredBy: "installation", Readiness: fwire.DeclarationReadinessReady, Role: fwire.DeclarationRoleProvider, Described: []fwire.ServiceState{}})
	}
	return list, nil
}
func (modelHostsRegistry) Declare(string, fwire.Declaration) (fwire.DeclarationChange, error) {
	return fwire.DeclarationChange{Outcome: fwire.DeclarationEditOutcomeForbidden}, nil
}
func (modelHostsRegistry) Withdraw(string, string) (fwire.DeclarationChange, error) {
	return fwire.DeclarationChange{Outcome: fwire.DeclarationEditOutcomeForbidden}, nil
}
func (modelHostsRegistry) TurnOnDeclaration(string, string) (fwire.DeclarationChange, error) {
	return fwire.DeclarationChange{Outcome: fwire.DeclarationEditOutcomeForbidden}, nil
}
func (modelHostsRegistry) Observe(string, int64) (fwire.DeclarationObservation, error) {
	return fwire.DeclarationObservation{Outcome: fwire.DeclarationListOutcomeForbidden, Declarations: []fwire.DeclarationState{}}, nil
}

// modelHostsStandings answers registry@2 Standings: every declared engine
// is one OpenAbstractions shipped.
type modelHostsStandings struct{ hp5RegistryV2 }

func (modelHostsStandings) Standings() (fwire.ProviderStandingList, error) {
	list := fwire.ProviderStandingList{Outcome: fwire.DeclarationListOutcomePage, Revision: "providers-v2:r"}
	for _, name := range []string{"modelhost", "pytorch-image", "pytorch-video", "clipper"} {
		list.Standings = append(list.Standings, fwire.ProviderStanding{Name: name, Program: modelHostProgram(name), Standing: fwire.ProductStandingProduct})
	}
	return list, nil
}

func modelHostProgram(name string) string {
	return filepath.Join(os.TempDir(), "oa-rows-fixture", name+".exe")
}

// Architect ruling 2026-12-06, permission rows: the Panel's rule list words
// model rules by the kinds of models the engine package declares, folds the
// output pair into one row, and shows a duration only on a limited grant.
// Rules are stored in a real rights state file and read through the real
// /rights handler; the rows are worded by the Panel's own oaRuleWords.
func TestPermissionRowsReadModelKindsAndLimitedDurations(t *testing.T) {
	own(t)
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is required for the Panel script")
	}
	dir := t.TempDir()
	app := filepath.Join(dir, "opencode.exe")
	if err := os.WriteFile(app, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	actions := []string{grants.CompleteAction, grants.ContentWriteAction, grants.ContentReadAction}
	policy, err := rights.LoadDecisionPolicyWithDefinitions(filepath.Join(dir, "policy.json"), actions, nil)
	if err != nil {
		t.Fatal(err)
	}
	panelConfigRuntimeWith(t, func(o *host.Options) {
		o.RightsPolicy, o.RightsEndpoint = policy, sideEndpoint(t, o, "rights-authorization-v1", "-rights")
		o.RightsOperator = func(ctx context.Context, peer *identity.Peer) error { return ctx.Err() }
		at := sideEndpoint(t, o, "registry-v1", "-registry")
		l, err := listen.Listen(at)
		if err != nil {
			t.Fatal(err)
		}
		hosts := map[string][]string{"modelhost": {"chat", "embed"}, "pytorch-image": {"image"}, "pytorch-video": {"image", "video"}, "clipper": {"video"}}
		o.Registry, o.RegistryEndpoint = registryService{listener: l, handler: modelHostsRegistry{hosts}, v2: modelHostsStandings{}}, at
	})
	h := (&servicePanel{}).handler("test-key")
	revision := func() string {
		r := panelRequest(t, h, "/rights?cursor=", nil)
		return decodePanel[policyPageView](t, r.Code, r.Body.Bytes()).Revision
	}
	set := func(action, resource string, permit bool, ttl int64) {
		e := rightsEdit{Edit: "set", Revision: revision(), Account: "S-1-5-21-7", Program: app, Action: action, Resource: resource, Permit: permit, TTLMS: ttl}
		r := panelRequest(t, h, "/rights", e)
		if got := decodePanel[wire.PolicyEdit](t, r.Code, r.Body.Bytes()); got.Outcome != wire.PolicyEditOutcomeApplied {
			t.Fatalf("store %s %s: %+v", action, resource, got)
		}
	}
	set(grants.CompleteAction, "host:modelhost", true, 0)
	set(grants.CompleteAction, "host:pytorch-image", true, 0)
	set(grants.CompleteAction, "host:pytorch-video", true, 0)
	set(grants.CompleteAction, "host:clipper", false, int64(time.Hour/time.Millisecond))
	set(grants.ContentWriteAction, "output:image", true, 0)
	set(grants.ContentReadAction, "output:image", true, 0)

	r := panelRequest(t, h, "/rights?cursor=", nil)
	view := decodePanel[policyPageView](t, r.Code, r.Body.Bytes())
	labels := map[string]policyRuleView{}
	for _, row := range view.Rules {
		labels[row.Label] = row
	}
	for _, want := range []string{"Use chat models", "Use picture models", "Use picture and video models", "Use video models", "Save the pictures it makes and read them back"} {
		row, ok := labels[want]
		if !ok || row.Caption != "" {
			t.Errorf("no row %q with an empty caption in %+v", want, view.Rules)
		}
	}
	if len(view.Rules) != 5 || len(labels["Save the pictures it makes and read them back"].Also) != 1 {
		t.Fatalf("the output pair is not one row: %+v", view.Rules)
	}
	// The first-use question reads the same words.
	names := (&servicePanel{}).programTitler(context.Background())
	if got := firstUseSentence(trayPublisher{Names: names}, app, grants.CompleteAction, "host:pytorch-video"); !strings.Contains(got, "wants to use picture and video models.") {
		t.Errorf("question reads %q", got)
	}
	encoded, _ := json.Marshal(view.Rules)
	script := strings.TrimSuffix(strings.TrimPrefix(plainScript, "<script>"), "</script>")
	fixture := `const vm=require('node:vm'),fs=require('node:fs');
const context=vm.createContext({console,document:{documentElement:{dataset:{}},getElementById(){return null},addEventListener(){}},window:{},location:{search:''}});
context.window=context;vm.runInContext(fs.readFileSync(0,'utf8'),context);
const rows=` + string(encoded) + `;
for(const r of rows){const w=JSON.parse(vm.runInContext('JSON.stringify(oaRuleWords("x",'+JSON.stringify(r)+'))',context));console.log(w.label+' | '+w.caption)}`
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, node, "-e", fixture)
	command.Stdin = strings.NewReader(script)
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("%v %s", err, output)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(output)), "\n") {
		line = strings.TrimSpace(line)
		lower := strings.ToLower(line)
		for _, banned := range []string{"modelhost", "llama", "pytorch", "until removed"} {
			if strings.Contains(lower, banned) {
				t.Errorf("row %q names %q", line, banned)
			}
		}
		if limited := strings.Contains(line, "| Until "); limited != strings.HasPrefix(line, "Use video models") {
			t.Errorf("row %q: a duration shows only on the timed rule", line)
		}
	}
}
