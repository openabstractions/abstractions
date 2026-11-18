//go:build windows

package main

import (
	"bytes"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"slices"
	"testing"

	legacy "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-provider-kit/go/box"
)

// TestOpenCodeDeclarationRegistersThroughTheRegistry: OpenCode's two
// documents (the connector image's OA_APPLICATION_MANIFEST and
// OA_PANEL_MANIFEST, copied in testdata/opencode-connector, which the
// adopter's installer/test_core_copies.py keeps equal) register through the real
// applications@3 registration and schema. The name opencode admits only an
// OA-signed declaring image (A5-IDENTITY 2), so this unsigned fixture
// registers the same documents under a fixture name and title. The kept
// Panel manifest carries the agent section, agent_host and the box with the
// widenings the unsigned runtime's preview entry compiles. This unsigned
// fixture image has no OA release proof, so ReadPanel and ReadBox ignore
// agent_host and box (ruling 2026-11-28 adopters-declared-only 2.3, 2.4).
func TestOpenCodeDeclarationRegistersThroughTheRegistry(t *testing.T) {
	folder := filepath.Join("testdata", "opencode-connector")
	app, err := os.ReadFile(filepath.Join(folder, "application-manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	panel, err := os.ReadFile(filepath.Join(folder, "panel-manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, doc := range []*[]byte{&app, &panel} {
		named := bytes.Replace(*doc, []byte(`"name": "opencode"`), []byte(`"name": "`+openCodeFixtureApp+`"`), 1)
		named = bytes.Replace(named, []byte(`"name":"opencode"`), []byte(`"name":"`+openCodeFixtureApp+`"`), 1)
		named = bytes.Replace(named, []byte(`"opencode"]`), []byte(`"declaration-fixture"]`), 1)
		*doc = bytes.Replace(named, []byte(`"title":"OpenCode"`), []byte(`"title":"Declaration fixture"`), 1)
		if bytes.Contains(*doc, []byte(`"opencode"`)) {
			t.Fatalf("the fixture still names opencode: %s", *doc)
		}
	}
	run, subject, program := newPanelRun(t)
	useCatalogueDecoder(t, run.d)
	if err := os.WriteFile(program, namedResourcesPE(true, []string{oasetup.ApplicationManifestResourceName, oasetup.ApplicationPanelResourceName}, [][]byte{app, panel}), 0o600); err != nil {
		t.Fatal(err)
	}
	if out := run.d.registerApplicationV3(run.ctx, subject, fileid.Self, program, ""); out.Outcome != legacy.ApplicationOutcomeApplied {
		t.Fatalf("registration: %+v", out)
	}
	waitDirectory(t, run.d, func() bool {
		run.d.mu.RLock()
		defer run.d.mu.RUnlock()
		return run.d.v3.entries[openCodeFixtureApp].State == "enabled"
	})

	run.d.mu.RLock()
	kept, registered := run.d.keptPanelLocked(openCodeFixtureApp)
	run.d.mu.RUnlock()
	if !registered || kept == nil || !panelHasAgentSection(kept) {
		t.Fatalf("the kept OpenCode Panel manifest %+v declares no agent section", kept)
	}
	if h := kept.AgentHost; h == nil || h.Program != "Programs/@opencode-aidesktop/OpenCode.exe" ||
		!validCataloguePublisherKey(h.Signer) || h.UninstallKey == "" {
		t.Fatalf("the kept agent_host %+v", h)
	}
	checkOpenCodeBoxProgramPin(t, kept.Box)
	if kept.Box == nil || !slices.ContainsFunc(kept.Box.Widenings, func(w registrationwire.BoxWidening) bool { return w.Kind == box.AncestorAttributes }) {
		t.Fatalf("the kept box %+v lacks the ancestor-attributes widening", kept.Box)
	}

	got := run.d.readPanel(run.ctx, openCodeFixtureApp)
	if got.Outcome != applications.OutcomePage || got.Manifest == nil || got.Manifest.AgentHost != nil || got.Manifest.Box != nil ||
		!panelHasAgentSection(got.Manifest) {
		t.Fatalf("ReadPanel of the unsigned fixture: %+v", got)
	}
}

const openCodeFixtureApp = "opencode-declaration-fixture"

// TestUnprovenBoxDeclarationIsIgnored: a kept Panel manifest whose image
// OA's release signer did not sign declares a box, and the app still reads
// unboxed with no source (adopters-declared-only 2.4).
func TestUnprovenBoxDeclarationIsIgnored(t *testing.T) {
	run, subject, program := newPanelRun(t)
	panel := fixturePanelManifest()
	panel.Box = &registrationwire.BoxDeclaration{Widenings: []registrationwire.BoxWidening{
		{Kind: "write-attributes", Reason: "The host writes module attributes"},
	}}
	writePanelImage(t, program, registrationwire.EncodePanelManifest(panel))
	if out := run.d.registerApplicationV3(run.ctx, subject, fileid.Self, program, ""); out.Outcome != legacy.ApplicationOutcomeApplied {
		t.Fatalf("registration: %+v", out)
	}
	waitDirectory(t, run.d, func() bool {
		run.d.mu.RLock()
		defer run.d.mu.RUnlock()
		return run.d.v3.entries[fixturePanelApp].State == "enabled"
	})
	if got := run.d.readBox(run.ctx, fixturePanelApp); got.Outcome != applications.OutcomePage || got.Boxed || got.Source != applications.BoxSourceNone {
		t.Fatalf("ReadBox of an unproven box declaration = %+v", got)
	}
}
