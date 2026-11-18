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
)

// The kept-class path is chosen by the manifest's declaration alone: the
// offered class, the request's action and its command must all agree.
func TestKeptClassCommandReadsTheDeclaration(t *testing.T) {
	request := func(action, resource string) registrationwire.RequestedPermission {
		return registrationwire.RequestedPermission{Action: action, Resource: resource, Purpose: "Change what is open."}
	}
	manifest := func(class appmodel.CommandClass, requests ...registrationwire.RequestedPermission) *registrationwire.Manifest {
		return &registrationwire.Manifest{Name: "sketchpad", Offers: appmodel.CommandDeclaration{Commands: []appmodel.DeclaredCommand{
			{Name: "canvas.edit", Class: class}, {Name: "canvas.read", Class: appmodel.CommandClassRead}}}, Requests: requests}
	}
	edit := request("abstraction.facade/command.edit", `{"command":"canvas.edit"}`)
	for _, tc := range []struct {
		name    string
		m       *registrationwire.Manifest
		tool    string
		class   appmodel.CommandClass
		kept    bool
		offered bool
	}{
		{"declared", manifest(appmodel.CommandClassEdit, edit), "canvas.edit", appmodel.CommandClassEdit, true, true},
		{"destroy remains person-only", manifest(appmodel.CommandClassDestroy, request("abstraction.facade/command.destroy", `{"command":"canvas.edit"}`)), "canvas.edit", appmodel.CommandClassDestroy, true, true},
		{"no request", manifest(appmodel.CommandClassEdit), "canvas.edit", appmodel.CommandClassEdit, false, true},
		{"other command", manifest(appmodel.CommandClassEdit, edit), "canvas.read", appmodel.CommandClassRead, false, true},
		{"offered as commit", manifest(appmodel.CommandClassCommit, edit), "canvas.edit", appmodel.CommandClassCommit, false, false},
		{"commit action", manifest(appmodel.CommandClassEdit, request("abstraction.facade/command.commit", `{"command":"canvas.edit"}`)), "canvas.edit", appmodel.CommandClassEdit, false, false},
		{"unknown member", manifest(appmodel.CommandClassEdit, request("abstraction.facade/command.edit", `{"command":"canvas.edit","class":"edit"}`)), "canvas.edit", appmodel.CommandClassEdit, false, true},
		{"spaced", manifest(appmodel.CommandClassEdit, request("abstraction.facade/command.edit", `{ "command": "canvas.edit" }`)), "canvas.edit", appmodel.CommandClassEdit, true, true},
		{"member case", manifest(appmodel.CommandClassEdit, request("abstraction.facade/command.edit", `{"Command":"canvas.edit"}`)), "canvas.edit", appmodel.CommandClassEdit, false, true},
		{"repeated member", manifest(appmodel.CommandClassEdit, request("abstraction.facade/command.edit", `{"command":"canvas.read","command":"canvas.edit"}`)), "canvas.edit", appmodel.CommandClassEdit, false, true},
		{"trailing bytes", manifest(appmodel.CommandClassEdit, request("abstraction.facade/command.edit", `{"command":"canvas.edit"}}`)), "canvas.edit", appmodel.CommandClassEdit, false, true},
		{"legacy string", manifest(appmodel.CommandClassEdit, request("abstraction.facade/command.edit", `"app:sketchpad"`)), "canvas.edit", appmodel.CommandClassEdit, false, true},
		{"unoffered command", manifest(appmodel.CommandClassEdit, request("abstraction.facade/command.edit", `{"command":"canvas.erase"}`)), "canvas.edit", appmodel.CommandClassEdit, false, false},
	} {
		if got := keptClassCommand(tc.m, tc.tool, tc.class); got != tc.kept {
			t.Errorf("%s: keptClassCommand = %v", tc.name, got)
		}
		if got := keptClassRequestsOffered(tc.m); got != tc.offered {
			t.Errorf("%s: keptClassRequestsOffered = %v", tc.name, got)
		}
	}
	raw := registrationwire.EncodeManifest(&registrationwire.Manifest{Version: "applications@3", Name: "sketchpad", Title: "Sketchpad",
		Offers: appmodel.CommandDeclaration{Version: "appmodel@1", Commands: []appmodel.DeclaredCommand{{Name: "canvas.edit", Class: appmodel.CommandClassEdit}}},
		Host:   registrationwire.HostRecipe{Arguments: []string{}, ReadinessDeadlineMs: 1000}, Requests: []registrationwire.RequestedPermission{edit},
		Network: registrationwire.NetworkRequirement{Hosts: []string{}}, Needs: registrationwire.Needs{Files: []downloadrequest.Request{}, Models: []registrationwire.ModelNeed{}},
		Verbs: []registrationwire.ActivationVerb{}})
	if !keptClassDeclaredRaw(raw, "canvas.edit", "edit") || keptClassDeclaredRaw(raw, "canvas.edit", "commit") || keptClassDeclaredRaw(raw, "canvas.read", "edit") {
		t.Fatal("stored declaration read wrong")
	}
}

// ComfyUI's two signed manifests, copied under testdata/comfyui, ask for the
// kept-class permission for graph.edit, and registration admits them with the
// real rights catalogue.
// A request that names a different command or class refuses the manifest.
func TestComfyUIManifestsAskForKeptGraphEdit(t *testing.T) {
	catalog, err := grants.SelectorPermissionDefinitions(grants.SelectorServices{})
	if err != nil {
		t.Fatal(err)
	}
	g := &applicationV3Gateway{policy: &runtimeRights{policy: &rights.DecisionPolicy{Definitions: catalog}}}
	for _, path := range []string{"connector/application-manifest.json", "installer/backendlaunch/application-manifest.json"} {
		raw, err := os.ReadFile(filepath.Join("testdata", "comfyui", filepath.FromSlash(path)))
		if err != nil {
			t.Fatal(err)
		}
		m, err := g.parseManifest(raw, "", nil, false)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		if !keptClassCommand(m, "graph.edit", appmodel.CommandClassEdit) || keptClassCommand(m, "graph.run", appmodel.CommandClassCommit) {
			t.Fatalf("%s: kept-class declaration read wrong", path)
		}
		for _, bad := range []string{
			strings.Replace(string(raw), `"resource":{"command":"graph.edit"}`, `"resource":{"command":"graph.erase"}`, 1),
			strings.Replace(string(raw), `"resource":{"command":"graph.edit"}`, `"resource":{"command":"graph.run"}`, 1),
			strings.Replace(string(raw), `{"action":"abstraction.facade/command.edit","resource":{"command":"graph.edit"}`, `{"action":"abstraction.facade/command.commit","resource":{"command":"graph.edit"}`, 1),
		} {
			if bad == string(raw) {
				t.Fatalf("%s: the request text changed; update this test", path)
			}
			if _, err := g.parseManifest([]byte(bad), "", nil, false); err == nil {
				t.Fatalf("%s: an invalid kept-class request was admitted", path)
			}
		}
	}
}
