package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
)

// pictureIntegrations answers each integration's connection calls as its
// app on the picture's computer would: Codex is not installed, ComfyUI's
// helper does not answer, the others start their installed helpers.
type pictureIntegrations struct{}

func (pictureIntegrations) command(_ context.Context, name, _ string) (appmodel.CommandResult, error) {
	if name == "oa-comfyui-integration" {
		return appmodel.CommandResult{}, errors.New("the helper did not start")
	}
	return appmodel.CommandResult{Outcome: appmodel.CommandOutcomeApplied, Revision: "r1"}, nil
}

func (pictureIntegrations) host(_ context.Context, name string) (hostFacts, error) {
	switch name {
	case "oa-comfyui-integration":
		return hostFacts{}, errors.New("the helper did not start")
	case "oa-codex-integration":
		return hostFacts{Installed: false}, nil
	}
	return hostFacts{Installed: true, Running: name == "oa-claude-integration", Connected: true}, nil
}

// TestAppsPictureSnapshot writes the runtime's ObserveConnections answer
// for a computer used for a few weeks, for the Apps page's pictures. It
// runs the real directory, removal record and connection calls. It is
// opt-in: OA_APPS_PICTURE_OUT names the file to write.
func TestAppsPictureSnapshot(t *testing.T) {
	out := os.Getenv("OA_APPS_PICTURE_OUT")
	if out == "" {
		t.Skip("set OA_APPS_PICTURE_OUT to write the Apps picture snapshot")
	}
	run := newRemovalRun(t)
	manifest, err := os.ReadFile(privateInput(t, "..", "openabstractions-flat", "abstraction-facade", "go", "oatest", "agent", "testdata", "oa-example-integration", "application-manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	host := joinPressWork(t, &applicationsHost{directory: run.d, integrationCalls: pictureIntegrations{}, v3: run.gateway})
	for _, app := range []struct{ name, title string }{
		{"oa-claude-integration", "Claude Code"}, {"oa-opencode-integration", "OpenCode"},
		{"oa-comfyui-integration", "ComfyUI"}, {"oa-codex-integration", "Codex"},
	} {
		if r := run.register(app.name, app.title); r.Outcome != wire.ApplicationOutcomeApplied {
			t.Fatalf("register %s: %+v", app.name, r)
		}
		run.d.mu.Lock()
		f := run.d.v3.files[app.name]
		f.Raw = manifest
		run.d.v3.files[app.name] = f
		run.d.mu.Unlock()
		//unchecked: ComfyUI's and Codex's outcomes are the states pictured
		_ = host.connectApp(t.Context(), run.d.owner, app.name, applications.ConnectedByYourInstall)
	}
	installed := time.Now().AddDate(0, 0, -19)
	run.d.connections.update("oa-claude-integration", func(r *appConnection) {
		r.InstalledAt, r.UpdatedAt, r.AttachedAt, r.Chats = installed, installed, time.Now(), 3
	})
	host.checkApp(t.Context(), run.d.owner, "oa-comfyui-integration")
	if out := run.removeForPerson("oa-opencode-integration"); out.Outcome != applications.OutcomeApplied {
		t.Fatalf("turn off OpenCode: %+v", out)
	}
	write := func(file string) []applications.ApplicationConnection {
		page := run.d.observeConnections(t.Context(), run.panel, "", 0, func() error { return nil })
		if page.Outcome != applications.OutcomePage {
			t.Fatalf("%+v", page)
		}
		// The test registrations come from an unsigned program; the installed
		// integrations they stand for carry OpenAbstractions' signature.
		for i := range page.Applications {
			page.Applications[i].Publisher = "OpenAbstractions"
		}
		raw, err := json.MarshalIndent(page.Applications, "", " ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		for _, a := range page.Applications {
			t.Logf("%s: %s %s", a.Title, a.State, a.Reason)
		}
		return page.Applications
	}
	_ = write(out)
	// Claude Code after the person's Turn off, then after Turn on.
	if r := run.removeForPerson("oa-claude-integration"); r.Outcome != applications.OutcomeApplied {
		t.Fatalf("turn off Claude Code: %+v", r)
	}
	revision, openCode := "", ""
	for _, a := range write(strings.TrimSuffix(out, ".json") + "-off.json") {
		switch a.Application {
		case "oa-claude-integration":
			revision = a.Revision
		case "oa-opencode-integration":
			openCode = a.Revision
		}
	}
	// Turn on is the Panel's Connect. The picture's apps are not installed
	// images, so the stand-in registers Claude Code again as discovery
	// would for an installed one, and Turn on completes it.
	request := applications.ChangeRequest{Application: "oa-claude-integration", ExpectedRevision: revision}
	turnOn := func() applications.ConnectResult {
		return host.turnOn(t.Context(), run.panel, request, func() error { return nil })
	}
	if r := turnOn(); r.Outcome != applications.ConnectOutcomeApplied && r.Outcome != applications.ConnectOutcomeUnchanged {
		t.Fatalf("turn on Claude Code: %+v", r)
	}
	if !run.d.registeredName("oa-claude-integration") {
		// The picture's apps share one test program, and OpenCode's removal
		// would refuse Claude Code's registration by that program.
		if r, _ := run.d.clearRemoval(t.Context(), "oa-opencode-integration", openCode); r.Outcome != applications.ConnectOutcomeApplied {
			t.Fatalf("clear OpenCode's removal: %+v", r)
		}
		if r := run.register("oa-claude-integration", "Claude Code"); r.Outcome != wire.ApplicationOutcomeApplied {
			t.Fatalf("register Claude Code again: %+v", r)
		}
		run.d.mu.Lock()
		again := run.d.v3.files["oa-claude-integration"]
		again.Raw = manifest
		run.d.v3.files["oa-claude-integration"] = again
		run.d.mu.Unlock()
		if err := host.connectApp(t.Context(), run.d.owner, "oa-claude-integration", applications.ConnectedByTurnOn); err != nil {
			t.Fatalf("turn on Claude Code: %v", err)
		}
	}
	_ = write(strings.TrimSuffix(out, ".json") + "-on.json")
}
