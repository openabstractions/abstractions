//go:build windows

package main

import (
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"testing"

	legacy "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/grants"
	"github.com/openabstractions/abstraction-identity/fileid"
	rights "github.com/openabstractions/abstraction-rights/go"
)

// TestComfyUIPanelManifestRegistersThroughTheRegistry: the ComfyUI
// connector's two documents (the image's OA_APPLICATION_MANIFEST and
// OA_PANEL_MANIFEST resources, copied in testdata/comfyui-connector, which the
// adopter's installer/test_core_copies.py keeps equal) register through
// the real applications@3 registration and schema. After the person's Keep,
// ReadPanel answers the integration status section and the hosts commands
// section with its three inputs, both marked setup (ruling 2026-11-28
// adopters-declared-only 1.2, step 6).
func TestComfyUIPanelManifestRegistersThroughTheRegistry(t *testing.T) {
	folder := filepath.Join("testdata", "comfyui-connector")
	app, err := os.ReadFile(filepath.Join(folder, "application-manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	panel, err := os.ReadFile(filepath.Join(folder, "panel-manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	run, subject, program := newPanelRun(t)
	// The manifest asks for the kept-class permission for graph.edit.
	useCatalogueDecoder(t, run.d)
	if err := os.WriteFile(program, namedResourcesPE(true, []string{oasetup.ApplicationManifestResourceName, oasetup.ApplicationPanelResourceName}, [][]byte{app, panel}), 0o600); err != nil {
		t.Fatal(err)
	}
	if out := run.d.registerApplicationV3(run.ctx, subject, fileid.Self, program, ""); out.Outcome != legacy.ApplicationOutcomeApplied {
		t.Fatalf("registration: %+v", out)
	}
	waitDirectory(t, run.d, func() bool {
		run.d.mu.Lock()
		defer run.d.mu.Unlock()
		return run.d.v3.entries["comfyui"].State == "enabled"
	})
	got := run.d.readPanel(run.ctx, "comfyui")
	if got.Outcome != applications.OutcomePage || got.Manifest == nil || got.Manifest.Panel == nil || len(got.Manifest.Panel.Sections) != 2 {
		t.Fatalf("ReadPanel after registration: %+v", got)
	}
	status, hosts := got.Manifest.Panel.Sections[0], got.Manifest.Panel.Sections[1]
	if status.Kind != registrationwire.PanelSectionKindStatus || status.Context != "integration" || !status.Setup {
		t.Fatalf("the integration section %+v", status)
	}
	if hosts.Kind != registrationwire.PanelSectionKindCommands || hosts.Context != "hosts" || !hosts.Setup {
		t.Fatalf("the hosts section %+v", hosts)
	}
	want := []registrationwire.PanelInput{
		{Command: "host.use", Member: "host", Source: registrationwire.PanelInputSourceEntity},
		{Command: "host.connect", Member: "host", Source: registrationwire.PanelInputSourceEntity},
		{Command: "host.add", Member: "folder", Source: registrationwire.PanelInputSourceFolder},
	}
	if len(hosts.Inputs) != len(want) {
		t.Fatalf("the hosts inputs %+v", hosts.Inputs)
	}
	for i := range want {
		if hosts.Inputs[i] != want[i] {
			t.Fatalf("the hosts input %d is %+v, not %+v", i, hosts.Inputs[i], want[i])
		}
	}
}

// useCatalogueDecoder installs the production manifest decoder, which reads
// a manifest's requests against the real rights catalogue.
func useCatalogueDecoder(t *testing.T, d *applicationDirectory) {
	t.Helper()
	catalog, err := grants.SelectorPermissionDefinitions(grants.SelectorServices{})
	if err != nil {
		t.Fatal(err)
	}
	d.v3.decode = (&applicationV3Gateway{policy: &runtimeRights{policy: &rights.DecisionPolicy{Definitions: catalog}}}).decoder
}
