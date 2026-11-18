package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	downloadrequest "github.com/openabstractions/abstraction-download/go/abstraction/download/request"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/grants"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

func starterRequest(action, resource string) registrationwire.RequestedPermission {
	return registrationwire.RequestedPermission{Action: action, Resource: resource, Purpose: "Only the agent that started it may stop it."}
}

func starterManifest(requests ...registrationwire.RequestedPermission) *registrationwire.Manifest {
	return &registrationwire.Manifest{Version: "applications@3", Name: "sketchpad", Title: "Sketchpad",
		Offers: appmodel.CommandDeclaration{Version: "appmodel@1", Commands: []appmodel.DeclaredCommand{
			{Name: "session.end", Class: appmodel.CommandClassCommit}, {Name: "canvas.read", Class: appmodel.CommandClassRead}}},
		Host: registrationwire.HostRecipe{Arguments: []string{}, ReadinessDeadlineMs: 1000}, Requests: requests,
		Network: registrationwire.NetworkRequirement{Hosts: []string{}}, Needs: registrationwire.Needs{Files: []downloadrequest.Request{}, Models: []registrationwire.ModelNeed{}},
		Verbs: []registrationwire.ActivationVerb{}}
}

// The starter-only path is chosen by the manifest's declaration alone: the
// offered command, its class and the request's caller must all agree.
func TestStarterCommandReadsTheDeclaration(t *testing.T) {
	commit := starterRequest("abstraction.facade/command.commit", `{"command":"session.end","caller":"starter"}`)
	for _, tc := range []struct {
		name             string
		m                *registrationwire.Manifest
		tool             string
		starter, offered bool
	}{
		{"declared", starterManifest(commit), "session.end", true, true},
		{"spaced", starterManifest(starterRequest("abstraction.facade/command.commit", `{ "command": "session.end", "caller": "starter" }`)), "session.end", true, true},
		{"no request", starterManifest(), "session.end", false, true},
		{"other command", starterManifest(commit), "canvas.read", false, true},
		{"class other than the command's", starterManifest(starterRequest("abstraction.facade/command.edit", `{"command":"session.end","caller":"starter"}`)), "session.end", false, false},
		{"unoffered command", starterManifest(starterRequest("abstraction.facade/command.commit", `{"command":"session.erase","caller":"starter"}`)), "session.end", false, false},
		{"binding tool", starterManifest(starterRequest("abstraction.facade/command.read", `{"command":"app_read","caller":"starter"}`)), "app_read", false, false},
		{"same command twice", starterManifest(commit, commit), "session.end", true, false},
		{"caller other than starter", starterManifest(starterRequest("abstraction.facade/command.commit", `{"command":"session.end","caller":"anyone"}`)), "session.end", false, true},
		{"members reordered", starterManifest(starterRequest("abstraction.facade/command.commit", `{"caller":"starter","command":"session.end"}`)), "session.end", false, true},
		{"extra member", starterManifest(starterRequest("abstraction.facade/command.commit", `{"command":"session.end","caller":"starter","class":"commit"}`)), "session.end", false, true},
		{"repeated member", starterManifest(starterRequest("abstraction.facade/command.commit", `{"command":"canvas.read","command":"session.end","caller":"starter"}`)), "session.end", false, true},
		{"member case", starterManifest(starterRequest("abstraction.facade/command.commit", `{"Command":"session.end","caller":"starter"}`)), "session.end", false, true},
		{"kept-class form", starterManifest(starterRequest("abstraction.facade/command.commit", `{"command":"session.end"}`)), "session.end", false, true},
	} {
		if _, got := starterCommand(tc.m, tc.tool); got != tc.starter {
			t.Errorf("%s: starterCommand = %v", tc.name, got)
		}
		if got := starterRequestsOffered(tc.m); got != tc.offered {
			t.Errorf("%s: starterRequestsOffered = %v", tc.name, got)
		}
	}
	if class, ok := starterCommand(starterManifest(commit), "session.end"); !ok || class != appmodel.CommandClassCommit {
		t.Fatal("declared class read wrong", class, ok)
	}
}

func starterRegistrationGateway(t *testing.T) *applicationV3Gateway {
	t.Helper()
	catalog, err := grants.SelectorPermissionDefinitions(grants.SelectorServices{})
	if err != nil {
		t.Fatal(err)
	}
	return &applicationV3Gateway{policy: &runtimeRights{policy: &rights.DecisionPolicy{Definitions: catalog}}}
}

// Registration reads the declaration with the real rights catalogue and
// manifest schema: a well-formed declaration registers, and each malformed
// one of the ruling's point 1 refuses the manifest.
func TestStarterCommandRegistrationRefusesMalformedDeclarations(t *testing.T) {
	g := starterRegistrationGateway(t)
	commit := starterRequest("abstraction.facade/command.commit", `{"command":"session.end","caller":"starter"}`)
	m, err := g.parseManifest(registrationwire.EncodeManifest(starterManifest(commit)), "", nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := starterCommand(m, "session.end"); !ok {
		t.Fatal("registered declaration not read")
	}
	unpurposed := commit
	unpurposed.Purpose = ""
	for name, requests := range map[string][]registrationwire.RequestedPermission{
		"unoffered command":         {starterRequest("abstraction.facade/command.commit", `{"command":"session.erase","caller":"starter"}`)},
		"class other than offered":  {starterRequest("abstraction.facade/command.edit", `{"command":"session.end","caller":"starter"}`)},
		"binding tool":              {starterRequest("abstraction.facade/command.read", `{"command":"app_read","caller":"starter"}`)},
		"same command twice":        {commit, commit},
		"caller other than starter": {starterRequest("abstraction.facade/command.commit", `{"command":"session.end","caller":"anyone"}`)},
		"extra member":              {starterRequest("abstraction.facade/command.commit", `{"command":"session.end","caller":"starter","class":"commit"}`)},
		"unknown action":            {starterRequest("abstraction.facade/command.erase", `{"command":"session.end","caller":"starter"}`)},
		"no purpose":                {unpurposed},
	} {
		if _, err := g.parseManifest(registrationwire.EncodeManifest(starterManifest(requests...)), "", nil, false); err == nil {
			t.Errorf("%s: a malformed starter declaration registered", name)
		}
	}
}

// The catalogue entry is a restriction: it serves no selector, so no rule
// and no Allow can ever be saved against it.
func TestStarterCommandProfileGrantsNothing(t *testing.T) {
	catalog, err := grants.SelectorPermissionDefinitions(grants.SelectorServices{})
	if err != nil {
		t.Fatal(err)
	}
	for _, action := range appmodel.CommandActions {
		d, ok := catalog.SelectorDefinition(rwire.PermissionKey{Action: action, ResourceProfile: grants.StarterCommandProfile})
		if !ok || d.Definition.Served || len(d.SupportedSelectors) != 0 || len(d.FirstUseSelectors) != 0 {
			t.Fatalf("%s: starter-command entry %+v %v", action, d, ok)
		}
		selection := rwire.PermissionSelection{Permission: rwire.PermissionKey{Action: action, ResourceProfile: grants.StarterCommandProfile},
			Selector: rwire.ResourceSelector{Kind: rwire.ResourceSelectorKindOne, Target: []byte(`{"command":"session.end","caller":"starter"}`)}}
		if catalog.ValidPermissionEffect(rwire.PermissionEffect{Subject: rwire.Subject{Account: "S-1-5-21-1", Program: `C:\agent.exe`}, Selections: []rwire.PermissionSelection{selection}}) {
			t.Fatalf("%s: a starter-command selection is a valid effect", action)
		}
	}
}

// ComfyUI's connector manifest, copied under testdata/comfyui, restricts
// backend.stop to its starter and registers with the real catalogue. The OA
// build's backend offers no backend.stop, and a declaration for it would
// refuse that manifest.
func TestComfyUIConnectorDeclaresStarterOnlyStop(t *testing.T) {
	g := starterRegistrationGateway(t)
	read := func(path string) []byte {
		raw, err := os.ReadFile(filepath.Join("testdata", "comfyui", filepath.FromSlash(path)))
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	connector := read("connector/application-manifest.json")
	m, err := g.parseManifest(connector, "", nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if class, ok := starterCommand(m, "backend.stop"); !ok || class != appmodel.CommandClassCommit {
		t.Fatal("connector manifest does not restrict backend.stop to its starter")
	}
	for _, tool := range []string{"graph.edit", "graph.run", "job.cancel", "workflow.run"} {
		if _, ok := starterCommand(m, tool); ok {
			t.Fatalf("%s restricted to the starter", tool)
		}
	}
	backend := read("installer/backendlaunch/application-manifest.json")
	if _, err := g.parseManifest(backend, "", nil, false); err != nil {
		t.Fatal(err)
	}
	declared := strings.Replace(string(backend), `"requests": [`, `"requests": [{"action":"abstraction.facade/command.commit","resource":{"command":"backend.stop","caller":"starter"},"purpose":"Stop."},`, 1)
	if declared == string(backend) {
		t.Fatal("the backend manifest's requests changed; update this test")
	}
	if _, err := g.parseManifest([]byte(declared), "", nil, false); err == nil {
		t.Fatal("a declaration for an unoffered command registered")
	}
}

// A revision that still offers a starter-only command but no longer
// restricts it never updates the kept entry silently.
func TestStarterDeclarationsDropped(t *testing.T) {
	commit := starterRequest("abstraction.facade/command.commit", `{"command":"session.end","caller":"starter"}`)
	declared := registrationwire.EncodeManifest(starterManifest(commit))
	plain := registrationwire.EncodeManifest(starterManifest())
	withdrawn := starterManifest()
	withdrawn.Offers.Commands = withdrawn.Offers.Commands[1:]
	for name, tc := range map[string]struct {
		older, newer []byte
		dropped      bool
	}{
		"kept":               {declared, declared, false},
		"dropped":            {declared, plain, true},
		"command withdrawn":  {declared, registrationwire.EncodeManifest(withdrawn), false},
		"added":              {plain, declared, false},
		"never declared":     {plain, plain, false},
		"undecodable before": {[]byte("{}"), plain, false},
	} {
		if got := starterDeclarationsDropped(tc.older, tc.newer); got != tc.dropped {
			t.Errorf("%s: starterDeclarationsDropped = %v", name, got)
		}
	}
}
