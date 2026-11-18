//go:build windows

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	configwire "github.com/openabstractions/abstraction-config/go/abstraction/config"
	legacy "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/manifest"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-provider-kit/go/box"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// fixturePanelApp is the test application of APP-PANEL-DECLARATIONS: one
// Panel section of each kind, a commands section with an entity and a
// folder input (ruling 2026-11-28 adopters-declared-only 2.2), and one
// setting of its own.
const fixturePanelApp = "fixture-panel-sections"

func fixturePanelManifest() *registrationwire.PanelManifest {
	return &registrationwire.PanelManifest{Name: fixturePanelApp,
		Settings: []registrationwire.SettingDeclaration{{Key: fixturePanelApp + ".mode", Kind: registrationwire.SettingKindChoice,
			Description: "How it works", Choices: []string{"careful", "quick"}, DefaultText: "quick"}},
		Panel: &registrationwire.PanelDeclaration{Sections: []registrationwire.PanelSection{
			{ID: "state", Title: "Connection", Kind: registrationwire.PanelSectionKindStatus, Context: "main", Setup: true},
			{ID: "actions", Title: "Actions", Kind: registrationwire.PanelSectionKindCommands, Context: "main", Inputs: []registrationwire.PanelInput{
				{Command: "host.connect", Member: "host", Source: registrationwire.PanelInputSourceEntity},
				{Command: "host.add", Member: "folder", Source: registrationwire.PanelInputSourceFolder}},
				Commands: []string{"host.connect", "host.add"}},
			{ID: "options", Title: "Options", Kind: registrationwire.PanelSectionKindSettings, Keys: []string{fixturePanelApp + ".mode"}},
			{ID: "folders", Title: "Folders", Kind: registrationwire.PanelSectionKindFolders},
			{ID: "assistant", Title: "Assistant", Kind: registrationwire.PanelSectionKindAgent},
		}}}
}

// writePanelImage writes an unsigned PE carrying the application manifest,
// which offers host.connect and host.add as edits and host.suggest as a
// proposal, and, when panel is not nil, the Panel manifest beside it.
func writePanelImage(t *testing.T, program string, panel []byte) {
	t.Helper()
	app := registrationwire.EncodeManifest(&registrationwire.Manifest{Version: "applications@3", Name: fixturePanelApp, Title: "Panel sections",
		Host: registrationwire.HostRecipe{ReadinessDeadlineMs: 1000}, Offers: appmodel.CommandDeclaration{Version: "appmodel@1", Commands: []appmodel.DeclaredCommand{
			{Name: "host.connect", Class: appmodel.CommandClassEdit}, {Name: "host.add", Class: appmodel.CommandClassEdit}, {Name: "host.suggest", Class: appmodel.CommandClassPropose}}}})
	names, payloads := []string{applicationManifestResourceName}, [][]byte{app}
	if panel != nil {
		names, payloads = append(names, applicationPanelResourceName), append(payloads, panel)
	}
	if err := os.WriteFile(program, namedResourcesPE(true, names, payloads), 0o600); err != nil {
		t.Fatal(err)
	}
}

func newPanelRun(t *testing.T) (*selfRegisteredRun, rwire.Subject, string) {
	t.Helper()
	run := newSelfRegisteredRun(t)
	if err := run.d.attachApplicationV3(run.ctx, unsignedTestDecoder); err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(t.TempDir(), "panel-sections.exe")
	return run, rwire.Subject{Account: run.f.answerer.Account, Program: identity.NormalizeSubjectProgram(program)}, program
}

// TestFixturePanelSectionsRegisterThroughTheRegistry: the fixture registers
// through the real applications@3 registration and schema with its Panel
// manifest; the person's Keep makes the kept document readable through
// ReadPanel, and its own setting a config key.
func TestFixturePanelSectionsRegisterThroughTheRegistry(t *testing.T) {
	run, subject, program := newPanelRun(t)
	writePanelImage(t, program, registrationwire.EncodePanelManifest(fixturePanelManifest()))
	if out := run.d.registerApplicationV3(run.ctx, subject, fileid.Self, program, ""); out.Outcome != legacy.ApplicationOutcomeApplied {
		t.Fatalf("registration: %+v", out)
	}
	if got := run.d.readPanel(run.ctx, fixturePanelApp); got.Outcome != applications.OutcomePage || got.Manifest != nil {
		t.Fatalf("a pending app's Panel manifest read %+v", got)
	}
	if _, ok := run.d.appSettingDescriptor(run.ctx, fixturePanelApp+".mode"); ok {
		t.Fatal("a pending app's setting is a config key")
	}
	q := selfRegisteredQuestion(t, run.f, run.d, fixturePanelApp)
	answer(t, run.f, q.ID, "keep")
	waitDirectory(t, run.d, func() bool {
		run.d.mu.Lock()
		defer run.d.mu.Unlock()
		return run.d.v3.entries[fixturePanelApp].State == "enabled"
	})
	got := run.d.readPanel(run.ctx, fixturePanelApp)
	if got.Outcome != applications.OutcomePage || got.Manifest == nil || got.Manifest.Panel == nil || !strings.HasPrefix(got.Digest, "sha256:") {
		t.Fatalf("ReadPanel after Keep: %+v", got)
	}
	kinds := []registrationwire.PanelSectionKind{}
	for _, s := range got.Manifest.Panel.Sections {
		kinds = append(kinds, s.Kind)
	}
	if len(kinds) != 5 || kinds[0] != registrationwire.PanelSectionKindStatus || kinds[1] != registrationwire.PanelSectionKindCommands ||
		kinds[2] != registrationwire.PanelSectionKindSettings || kinds[3] != registrationwire.PanelSectionKindFolders || kinds[4] != registrationwire.PanelSectionKindAgent {
		t.Fatalf("kept sections %v", kinds)
	}
	if inputs := got.Manifest.Panel.Sections[1].Inputs; len(inputs) != 2 || inputs[0] != fixturePanelManifest().Panel.Sections[1].Inputs[0] ||
		inputs[1].Source != registrationwire.PanelInputSourceFolder {
		t.Fatalf("kept inputs %+v", inputs)
	}
	d, ok := run.d.appSettingDescriptor(run.ctx, fixturePanelApp+".mode")
	if !ok || d.Kind != configwire.ValueKindChoice || d.Group != fixturePanelApp || d.Default == nil || d.Default.Choice != "quick" || d.Apply != configwire.ApplyModeLive {
		t.Fatalf("the kept setting's descriptor %+v %v", d, ok)
	}
	if _, ok := run.d.appSettingDescriptor(run.ctx, fixturePanelApp+".other"); ok {
		t.Fatal("an undeclared key of the app is a config key")
	}
	if got := run.d.readPanel(run.ctx, "nothing-here"); got.Outcome != applications.OutcomeUnknown {
		t.Fatalf("an unregistered name read %+v", got)
	}
	door := applications.NewApplicationsOperatorClient(&applications.ApplicationsOperatorDispatcher{Handler: &applicationsOperatorReceiver{host: &applicationsHost{directory: run.d}, ctx: context.Background()}})
	if got, err := door.ReadPanel(fixturePanelApp); err != nil || got.Outcome != applications.OutcomeForbidden || got.Manifest != nil {
		t.Fatalf("ReadPanel without the person's door: %+v %v", got, err)
	}
}

func TestKeptPanelAdopterReadLeavesRepairToTheRegistry(t *testing.T) {
	run, subject, program := newPanelRun(t)
	panel := fixturePanelManifest()
	panel.AgentHost = &registrationwire.AgentHost{Program: "Programs/vendor/host.exe", Signer: "authenticode-dn-sha256:" + strings.Repeat("12", 32)}
	panel.Box = &registrationwire.BoxDeclaration{Widenings: []registrationwire.BoxWidening{
		{Kind: "ancestor-attributes", Reason: "The host reads parent attributes"},
	}}
	writePanelImage(t, program, registrationwire.EncodePanelManifest(panel))
	if out := run.d.registerApplicationV3(run.ctx, subject, fileid.Self, program, ""); out.Outcome != legacy.ApplicationOutcomeApplied {
		t.Fatalf("registration: %+v", out)
	}
	q := selfRegisteredQuestion(t, run.f, run.d, fixturePanelApp)
	answer(t, run.f, q.ID, "keep")
	waitDirectory(t, run.d, func() bool {
		run.d.mu.RLock()
		defer run.d.mu.RUnlock()
		return run.d.v3.entries[fixturePanelApp].State == "enabled"
	})
	run.d.mu.RLock()
	snapshot := run.d.panelAdopterSnapshotLocked(run.ctx, fixturePanelApp)
	recordPath := run.d.v3.filePath(run.d.v3.entries[fixturePanelApp].FileRevision)
	run.d.mu.RUnlock()
	if snapshot == nil {
		t.Fatal("the ordinary kept registration did not yield a stored snapshot")
	}
	withoutProof := run.d.readPanel(run.ctx, fixturePanelApp)
	if withoutProof.Outcome != applications.OutcomePage || withoutProof.Manifest == nil ||
		withoutProof.Manifest.AgentHost != nil || withoutProof.Manifest.Box != nil ||
		withoutProof.Manifest.Panel == nil || len(withoutProof.Manifest.Panel.Sections) != len(panel.Panel.Sections) {
		t.Fatalf("unsigned adopter projection: %+v", withoutProof)
	}
	changed := append(bytes.Clone(snapshot.record), '\n')
	if err := os.WriteFile(recordPath, changed, 0o600); err != nil {
		t.Fatal(err)
	}
	indexPath := filepath.Join(snapshot.dir, "index.json")
	descriptorsPath := filepath.Join(run.d.dir, "descriptors.json")
	read := func(path string) []byte {
		t.Helper()
		value, err := os.ReadFile(path)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		return value
	}
	descriptors := read(descriptorsPath)
	roleProjection := &applicationRoles{}
	run.d.roles.Store(roleProjection)
	generation, writes := run.d.agentAdmissionGeneration(), run.d.agentAdmissionWrites()
	if got := run.d.readPanel(run.ctx, fixturePanelApp); got.Outcome != applications.OutcomePage ||
		got.Manifest == nil || got.Manifest.AgentHost != nil || got.Manifest.Box != nil || got.Digest != withoutProof.Digest {
		t.Fatalf("retained projection from a record needing repair: %+v", got)
	}
	if !bytes.Equal(snapshot.index, read(indexPath)) || !bytes.Equal(changed, read(recordPath)) ||
		!bytes.Equal(descriptors, read(descriptorsPath)) || run.d.roles.Load() != roleProjection ||
		generation != run.d.agentAdmissionGeneration() || writes != run.d.agentAdmissionWrites() {
		t.Fatal("a Panel read changed registration bytes, the role projection or admission state")
	}
}

func TestKeptPanelManifestIgnoresMalformedOlderAdopterMembers(t *testing.T) {
	for _, raw := range []string{
		`{"agent_host":false,"name":"legacy-panel","panel":{"sections":[{"id":"main","title":"Status","kind":"status","context":"main"}]},"box":{"widenings":[]}}`,
		`{"name":"legacy-panel","box":["invalid"],"panel":{"sections":[{"id":"main","title":"Status","kind":"status","context":"main"}]}}`,
		`{"name":"legacy-panel","panel":{"sections":[{"id":"main","title":"Status","kind":"status","context":"main"}]},"agent_host":{"program":"vendor.exe","signer":"Display name"}}`,
	} {
		if _, err := manifest.ParsePanelManifest([]byte(raw), "legacy-panel", nil); err == nil {
			t.Fatalf("fresh registration accepted malformed adopter metadata: %s", raw)
		}
		got, _, err := manifest.ParseKeptPanelManifest([]byte(raw), "legacy-panel", nil)
		if err != nil || got == nil || got.AgentHost != nil || got.Box != nil ||
			got.Panel == nil || len(got.Panel.Sections) != 1 || got.Panel.Sections[0].ID != "main" {
			t.Fatalf("old kept metadata: %+v %v", got, err)
		}
	}
	for _, raw := range []string{
		`{"agent_host":false,"name":"legacy-panel","name":"legacy-panel"}`,
		`{"agent_host":false,"name":"legacy-panel","panel":false}`,
		`{"agent_host":false,"name":"legacy-panel"} {}`,
	} {
		if _, _, err := manifest.ParseKeptPanelManifest([]byte(raw), "legacy-panel", nil); err == nil {
			t.Fatalf("filtering adopter metadata accepted an invalid ordinary Panel: %s", raw)
		}
	}
}

func TestKeptPanelMalformedAdopterReportsOneCacheMiss(t *testing.T) {
	const app = "legacy-adopter-log"
	raw := []byte(`{"name":"legacy-adopter-log","agent_host":false}`)
	var logged bytes.Buffer
	writer := log.Writer()
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(writer) })
	for range 2 {
		panel, err := parseKeptPanel(raw, app, nil)
		if err != nil || panel == nil || panel.Name != app || panel.AgentHost != nil {
			t.Fatalf("the ordinary Panel was not retained: %+v %v", panel, err)
		}
	}
	if n := strings.Count(logged.String(), "malformed kept adopter declarations of "+app+" are hidden"); n != 1 {
		t.Fatalf("expected one cache-miss diagnostic, got %d: %s", n, logged.String())
	}
}

// TestPanelManifestRegistrationRefusals: registration refuses each malformed
// declaration and keeps nothing.
func TestPanelManifestRegistrationRefusals(t *testing.T) {
	valid := registrationwire.EncodePanelManifest(fixturePanelManifest())
	edit := func(change func(m map[string]any)) []byte {
		var m map[string]any
		if err := json.Unmarshal(valid, &m); err != nil {
			t.Fatal(err)
		}
		change(m)
		raw, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	sections := func(m map[string]any) []any { return m["panel"].(map[string]any)["sections"].([]any) }
	section := func(m map[string]any, i int) map[string]any { return sections(m)[i].(map[string]any) }
	input := func(m map[string]any, i int) map[string]any {
		return section(m, 1)["inputs"].([]any)[i].(map[string]any)
	}
	folderInput := map[string]any{"command": "host.add", "member": "folder", "source": "folder"}
	cases := map[string][]byte{
		// Ruling 2026-11-28 adopters-declared-only 2.1 and 2.2.
		"second agent section": edit(func(m map[string]any) {
			m["panel"].(map[string]any)["sections"] = append(sections(m), map[string]any{"id": "assistant_two", "title": "Assistant", "kind": "agent"})
		}),
		"agent with context": edit(func(m map[string]any) { section(m, 4)["context"] = "main" }),
		"agent with keys":    edit(func(m map[string]any) { section(m, 4)["keys"] = []any{fixturePanelApp + ".mode"} }),
		"agent with pane": edit(func(m map[string]any) {
			section(m, 4)["pane"] = map[string]any{"bundle": "pane/index.html", "sha256": strings.Repeat("ab", 32), "api": "pane-host@1"}
		}),
		"agent with inputs":            edit(func(m map[string]any) { section(m, 4)["inputs"] = []any{folderInput} }),
		"inputs on a status section":   edit(func(m map[string]any) { section(m, 0)["inputs"] = []any{folderInput} }),
		"input command not offered":    edit(func(m map[string]any) { input(m, 0)["command"] = "host.remove" }),
		"input command that proposes":  edit(func(m map[string]any) { input(m, 0)["command"] = "host.suggest" }),
		"input command repeated":       edit(func(m map[string]any) { input(m, 1)["command"] = "host.connect" }),
		"input member spelling":        edit(func(m map[string]any) { input(m, 0)["member"] = "Host" }),
		"input source unknown":         edit(func(m map[string]any) { input(m, 1)["source"] = "clipboard" }),
		"entity input without context": edit(func(m map[string]any) { delete(section(m, 1), "context") }),
		// Amendment B: a commands section's command list.
		"commands on a status section": edit(func(m map[string]any) { section(m, 0)["commands"] = []any{"host.add"} }),
		"listed command not offered": edit(func(m map[string]any) {
			section(m, 1)["commands"] = []any{"host.connect", "host.add", "host.remove"}
		}),
		"listed command that proposes": edit(func(m map[string]any) {
			section(m, 1)["commands"] = []any{"host.connect", "host.add", "host.suggest"}
		}),
		"listed command repeated": edit(func(m map[string]any) {
			section(m, 1)["commands"] = []any{"host.connect", "host.add", "host.add"}
		}),
		"list omits an input command": edit(func(m map[string]any) { section(m, 1)["commands"] = []any{"host.connect"} }),
		"unknown kind":                edit(func(m map[string]any) { section(m, 3)["kind"] = "graph" }),
		"context outside the app":     edit(func(m map[string]any) { section(m, 0)["context"] = "other:main" }),
		"repeated id":                 edit(func(m map[string]any) { section(m, 1)["id"] = "state" }),
		"key outside the app":         edit(func(m map[string]any) { m["settings"].([]any)[0].(map[string]any)["key"] = "other-app.mode" }),
		"undeclared key":              edit(func(m map[string]any) { section(m, 2)["keys"] = []any{fixturePanelApp + ".speed"} }),
		"status without context":      edit(func(m map[string]any) { delete(section(m, 0), "context") }),
		"member the kind lacks":       edit(func(m map[string]any) { section(m, 3)["context"] = "main" }),
		"another app's name":          edit(func(m map[string]any) { m["name"] = "other-app" }),
		"catalogue prefix":            edit(func(m map[string]any) { m["settings"].([]any)[0].(map[string]any)["key"] = "download.mode" }),
		"default outside choices":     edit(func(m map[string]any) { m["settings"].([]any)[0].(map[string]any)["default_text"] = "slow" }),
		"more than 16 sections": edit(func(m map[string]any) {
			all := sections(m)
			for i := 0; len(all) < 17; i++ {
				all = append(all, map[string]any{"id": "more" + string(rune('a'+i)), "title": "More", "kind": "folders"})
			}
			m["panel"].(map[string]any)["sections"] = all
		}),
		"malformed": []byte(`{"name":`),
		// A5-HOSTS 1: box.host is checked as agent_host is.
		"box host signer by display name": edit(func(m map[string]any) {
			m["box"] = map[string]any{"widenings": []any{}, "host": map[string]any{"program": "Programs/vendor/cli.exe", "signer": "Vendor Inc"}}
		}),
		"box host program outside the folder": edit(func(m map[string]any) {
			m["box"] = map[string]any{"widenings": []any{}, "host": map[string]any{"program": "../vendor/cli.exe", "signer": "authenticode-dn-sha256:" + strings.Repeat("12", 32)}}
		}),
	}
	run, subject, program := newPanelRun(t)
	for name, raw := range cases {
		writePanelImage(t, program, raw)
		out := run.d.registerApplicationV3(run.ctx, subject, fileid.Self, program, "")
		if out.Outcome != legacy.ApplicationOutcomeInvalid || out.Reason != "panel" {
			t.Errorf("%s: registration answered %+v", name, out)
		}
	}
	run.d.mu.Lock()
	_, kept := run.d.v3.entries[fixturePanelApp]
	run.d.mu.Unlock()
	if kept {
		t.Fatal("a refused declaration was kept")
	}
	// The same image without a Panel manifest registers and declares nothing.
	writePanelImage(t, program, nil)
	if out := run.d.registerApplicationV3(run.ctx, subject, fileid.Self, program, ""); out.Outcome != legacy.ApplicationOutcomeApplied {
		t.Fatalf("an image without a Panel manifest: %+v", out)
	}
}

// TestGrantBoxFolderKeepsThePersonsPick: the person door gives an app's box
// the folder the person picked; ReadBoxGrants and the box's own record show
// it picked; an app's own call is refused.
func TestGrantBoxFolderKeepsThePersonsPick(t *testing.T) {
	d, _ := boxStateDirectory(t)
	root, err := d.boxGrantsRoot()
	if err != nil {
		t.Fatal(err)
	}
	workspace, folder := t.TempDir(), t.TempDir()
	b, err := box.Locate(root, fixturePanelApp, workspace)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(b.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if got := d.readBoxGrants(fixturePanelApp); got.Outcome != applications.OutcomePage || len(got.Workspaces) != 0 || got.Omitted != 1 {
		t.Fatalf("a box that never ran reads %+v", got)
	}
	got := d.grantBoxFolder(context.Background(), fixturePanelApp, workspace, folder, false)
	if got.Outcome != applications.OutcomeApplied || len(got.Workspaces) != 1 || len(got.Workspaces[0].Grants) != 1 {
		t.Fatalf("GrantBoxFolder = %+v", got)
	}
	grant := got.Workspaces[0].Grants[0]
	if !grant.Picked || grant.Read || !strings.EqualFold(filepath.Clean(grant.Folder), filepath.Clean(folder)) {
		t.Fatalf("the kept grant %+v", grant)
	}
	if read := d.readBoxGrants(fixturePanelApp); read.Outcome != applications.OutcomePage || len(read.Workspaces) != 1 || len(read.Workspaces[0].Grants) != 1 {
		t.Fatalf("ReadBoxGrants after the pick = %+v", read)
	}
	raw, err := os.ReadFile(filepath.Join(b.Dir, "box.json"))
	if err != nil || !strings.Contains(string(raw), `"picked": true`) {
		t.Fatalf("the box's record: %s %v", raw, err)
	}
	if got := d.grantBoxFolder(context.Background(), fixturePanelApp, workspace, "relative", false); got.Outcome != applications.OutcomeInvalid {
		t.Fatalf("a relative folder: %+v", got)
	}
	door := applications.NewApplicationsOperatorClient(&applications.ApplicationsOperatorDispatcher{Handler: &applicationsOperatorReceiver{host: &applicationsHost{directory: d}, ctx: context.Background()}})
	if got, err := door.GrantBoxFolder(fixturePanelApp, workspace, folder, true); err != nil || got.Outcome != applications.OutcomeForbidden {
		t.Fatalf("GrantBoxFolder without the person's door = %+v %v", got, err)
	}
	if got, err := door.ReadBoxGrants(fixturePanelApp); err != nil || got.Outcome != applications.OutcomeForbidden {
		t.Fatalf("ReadBoxGrants without the person's door = %+v %v", got, err)
	}
}

// A kept Panel manifest whose inputs or command list the kept application
// manifest no longer offers hides only that section, with one log line; the other
// sections and the settings stay. An application manifest that no longer
// decodes offers nothing.
func TestKeptPanelHidesOnlyTheSectionWithStaleInputs(t *testing.T) {
	var logged bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(previous) })
	listOnly := fixturePanelManifest()
	listOnly.Panel.Sections[1].Inputs = nil
	listOnly.Panel.Sections[1].Commands = []string{"host.connect"}
	narrower := registrationwire.EncodeManifest(&registrationwire.Manifest{Version: "applications@3", Name: fixturePanelApp, Title: "Panel sections",
		Host: registrationwire.HostRecipe{ReadinessDeadlineMs: 1000}, Offers: appmodel.CommandDeclaration{Version: "appmodel@1", Commands: []appmodel.DeclaredCommand{
			{Name: "host.add", Class: appmodel.CommandClassEdit}}}})
	for name, c := range map[string]struct{ panel, appManifest []byte }{
		"narrower offers":          {registrationwire.EncodePanelManifest(fixturePanelManifest()), narrower},
		"undecodable manifest":     {registrationwire.EncodePanelManifest(fixturePanelManifest()), []byte(`{"version":`)},
		"command list not offered": {registrationwire.EncodePanelManifest(listOnly), narrower},
	} {
		panel, appManifest := c.panel, c.appManifest
		logged.Reset()
		v, err := parseKeptPanel(panel, fixturePanelApp, appManifest)
		if err != nil || v == nil || v.Panel == nil {
			t.Fatalf("%s: %+v %v", name, v, err)
		}
		ids := []string{}
		for _, s := range v.Panel.Sections {
			ids = append(ids, s.ID)
		}
		if strings.Join(ids, ",") != "state,options,folders,assistant" || len(v.Settings) != 1 {
			t.Fatalf("%s: kept sections %v, settings %+v", name, ids, v.Settings)
		}
		if n := strings.Count(logged.String(), "kept Panel section actions of "+fixturePanelApp); n != 1 {
			t.Fatalf("%s: %d log lines: %s", name, n, logged.String())
		}
	}
}

// A Panel manifest change is a manifest change: two candidates that differ
// only in their Panel manifest are different candidates.
func TestPanelOnlyChangeIsAnotherCandidate(t *testing.T) {
	a := applicationV3ManifestFile{Raw: []byte("m"), Digest: "d", Panel: []byte(`{"name":"x"}`)}
	b := a
	b.Panel = []byte(`{"name":"y"}`)
	if !sameApplicationV3Candidate(a, a) || sameApplicationV3Candidate(a, b) {
		t.Fatal("a Panel-only change compares as the same candidate")
	}
}
