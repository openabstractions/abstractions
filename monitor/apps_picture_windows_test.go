//go:build windows

package main

import (
	"context"
	"encoding/json"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations/releases"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/probe"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	"github.com/openabstractions/abstraction-identity/listen"
	logwire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
	rightsclient "github.com/openabstractions/abstraction-rights/go/client"
)

// TestAppsPictureServer serves the real Panel on loopback for the Apps
// page's pictures: Your apps from the runtime's ObserveConnections answer
// that serve's TestAppsPictureSnapshot wrote (OA_APPS_PICTURE_SNAPSHOT),
// and Add more from a list file. It writes the Panel's address to
// OA_APPS_PICTURE_URL and serves until OA_APPS_PICTURE_STOP exists or the
// test's time ends. It is opt-in and opens no window.
func TestAppsPictureServer(t *testing.T) {
	snapshot, urlFile, stop := os.Getenv("OA_APPS_PICTURE_SNAPSHOT"), os.Getenv("OA_APPS_PICTURE_URL"), os.Getenv("OA_APPS_PICTURE_STOP")
	if snapshot == "" || urlFile == "" || stop == "" {
		t.Skip("set OA_APPS_PICTURE_SNAPSHOT, OA_APPS_PICTURE_URL and OA_APPS_PICTURE_STOP to serve the Apps pictures")
	}
	own(t)
	jobs := t.TempDir()
	panelConfigRuntimeWith(t, func(o *host.Options) {
		o.JobEndpoint, o.JobRoot, o.JobOwner = listen.Endpoint(fixtureName("apps-picture")+"j"), jobs, "apps-picture-owner"
	})
	// The snapshot is read on every call, so the picture tool can swap in
	// the state after Turn off or Turn on between two pictures.
	savedStates, savedPath, savedNative := appStates, appCatalogPath, appPageNative
	t.Cleanup(func() { appStates, appCatalogPath, appPageNative = savedStates, savedPath, savedNative })
	appStates = func(context.Context) ([]applications.ApplicationConnection, error) {
		raw, err := os.ReadFile(snapshot)
		if err != nil {
			return nil, err
		}
		var rows []applications.ApplicationConnection
		return rows, json.Unmarshal(raw, &rows)
	}
	// The app pages read Claude Code's registration from this stand-in.
	claude := registration.Manifest{Version: "applications@3", Name: "oa-claude-integration", Title: "Claude Code",
		Description: "Uses your local models and exchanges messages with your other assistants.",
		Host:        registration.HostRecipe{ReadinessDeadlineMs: 1000}}
	// OA_APPS_PICTURE_UPDATED draws Claude Code after an update: its
	// manifest asks for one request more, which nothing allows yet, and its
	// agent host has no answering right.
	updated := os.Getenv("OA_APPS_PICTURE_UPDATED") != ""
	if updated {
		claude.Requests = []registration.RequestedPermission{
			{Action: "abstraction.asks/question.ask", Resource: registration.Raw(`"account"`), Purpose: "Ask you questions"},
			{Action: "abstraction.download/file.fetch", Resource: registration.Raw(`"site:huggingface.co"`), Purpose: "Download models from Hugging Face"},
		}
	}
	// Claude Code's program is this test's own image, so its permissions
	// match it by file.
	claudeProgram, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	row := nativeRegistrationFixture(claude, claudeProgram, "r1", "sha256:"+strings.Repeat("a", 64), nil)
	transport := boxOwnApplicationFixtureTransport{
		directory: &applications.ApplicationsDispatcher{Handler: appConnectReading{row: row}},
		operator:  &applications.ApplicationsOperatorDispatcher{Handler: appConnectOldOperator{}},
	}
	appPageNative = func(_ *servicePanel, _ context.Context, name string) (setupApplications, error) {
		return &nativeApplications{application: name, transport: func(context.Context) applications.ApplicationsTransport { return transport }}, nil
	}
	list := filepath.Join(t.TempDir(), releases.InstalledTableName)
	if err := os.WriteFile(list, catalogDoc(`{"serial":3,"entries":[
	 {"application":"oa-goose-integration","title":"Goose","download":"https://openabstractions.org/apps/goose","installer_url":"https://openabstractions.org/apps/goose.exe","size":12582912,"app_download":"https://block.github.io/goose/"},
	 {"application":"oa-krita-integration","title":"Krita","download":"https://openabstractions.org/apps/krita","installer_url":"https://openabstractions.org/apps/krita.exe","size":9437184,"app_download":"https://krita.org/en/download/"},
	 {"application":"oa-gemini-integration","title":"Gemini CLI","needs":"Not released yet"},
	 {"application":"oa-codex-integration","title":"Codex","app_download":"https://chatgpt.com/codex"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	appCatalogPath = func() (string, error) { return list, nil }
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	key := "picture-key"
	// Claude Code's saved permissions, as a person would see them after a
	// few weeks.
	mine := rightsclient.Subject{Account: probe.Self().Account, Program: claudeProgram}
	savedRules := assistantRuleOperator
	t.Cleanup(func() { assistantRuleOperator = savedRules })
	assistantRuleOperator = func() assistantRules {
		rules := []rightsclient.PolicyRule{
			{Subject: mine, Action: "abstraction.asks/question.ask", Resource: "account", Permit: true},
			{Subject: mine, Action: "abstraction.asks/notification.post", Resource: "account", Permit: true},
			{Subject: mine, Action: "abstraction.model/lookup", Resource: "hf", Permit: true},
		}
		// OA_APPS_PICTURE_ONE draws an app with one permission.
		if os.Getenv("OA_APPS_PICTURE_ONE") != "" {
			rules = rules[2:]
		}
		return factsRules{rules: rules}
	}
	if updated {
		permitted, own := rwire.DecisionOutcomePermitted, rwire.DecisionSourceOwnRule
		withAppDefaults(t, &fakeAppDefaults{page: rwire.DefaultPage{Outcome: rwire.PolicyPageOutcomePage, Revision: "r1"},
			explained: map[string]rwire.DecisionExplanation{"abstraction.asks/question.ask account": {Outcome: permitted, PolicyRevision: "r1", Source: &own}}})
		savedDoor := appPanelDoor
		t.Cleanup(func() { appPanelDoor = savedDoor })
		appPanelDoor = func(context.Context) (appPanelOperator, error) {
			return pictureAgentHostDoor{name: claude.Name}, nil
		}
	}
	// The app page's facts read the applications@2 directory; this stand-in
	// lists Claude Code at the same program.
	panel := &servicePanel{}
	// The host apps stand in with Windows programs that carry real icons, so
	// the tiles show a program's icon: Notepad for Claude, Registry Editor
	// for OpenCode. Codex and ComfyUI have no host and show their letter.
	windows := os.Getenv("SystemRoot")
	claudeHost, opencodeHost := filepath.Join(windows, "System32", "notepad.exe"), filepath.Join(windows, "regedit.exe")
	panel.setupApps = &appPageDirectory{entries: []fwire.ApplicationEntry{
		{Descriptor: fwire.ApplicationDescriptor{Name: claude.Name, Program: claudeProgram, Title: claude.Title}, Scope: fwire.ScopeLocal},
		{Descriptor: fwire.ApplicationDescriptor{Name: "claude", Program: claudeHost, Title: "Claude"}, Scope: fwire.ScopeLocal},
		{Descriptor: fwire.ApplicationDescriptor{Name: "opencode", Program: opencodeHost, Title: "OpenCode"}, Scope: fwire.ScopeLocal},
	}}
	// Claude Code's one recent event: a message it sent to OpenCode.
	sent := time.Now().Add(-20 * time.Minute)
	savedHistory := messageActivityHistory
	t.Cleanup(func() { messageActivityHistory = savedHistory })
	messageActivityHistory = func(context.Context) (messageHistoryReader, logwire.ApplicationLogTarget, error) {
		return &messageHistoryFake{page: logwire.ApplicationLogPage{Outcome: logwire.HistoryPageOutcomePage, AtEnd: true, Records: []logwire.Record{{
			Msg: "Application message", Attrs: map[string]string{"oa_message": "1", "message_id": "m1", "kind": "note",
				"accepted_at": strconv.FormatInt(sent.UnixMilli(), 10), "expires_at": strconv.FormatInt(sent.Add(time.Hour).UnixMilli(), 10),
				"from_program": claudeProgram, "to_program": opencodeHost}}}}}, logwire.ApplicationLogTarget{Selection: logwire.ApplicationLogSelectionOneApp, Program: "native-runtime"}, nil
	}
	server := &http.Server{Handler: panel.handler(key)}
	go server.Serve(listener)
	t.Cleanup(func() { server.Close() })
	if err := os.WriteFile(urlFile, []byte("http://"+listener.Addr().String()+"/?k="+key), 0o600); err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(stop); err == nil {
			return
		}
		select {
		case <-t.Context().Done():
			return
		case <-time.After(pictureStopPoll):
		}
	}
}

// pictureAgentHostDoor reads a Panel manifest that declares an agent host.
type pictureAgentHostDoor struct{ name string }

func (d pictureAgentHostDoor) ReadPanel(application string) (applications.PanelReading, error) {
	return applications.PanelReading{Outcome: applications.OutcomePage, Application: application,
		Manifest: &registration.PanelManifest{Name: d.name, AgentHost: &registration.AgentHost{Program: "Programs/Claude/claude.exe", Signer: "authenticode-dn-sha256:ab"},
			Panel: &registration.PanelDeclaration{Sections: []registration.PanelSection{{Kind: registration.PanelSectionKindAgent}}}}}, nil
}

func (pictureAgentHostDoor) ReadBoxGrants(string) (applications.BoxGrants, error) {
	return applications.BoxGrants{Outcome: applications.OutcomeUnknown}, nil
}

func (pictureAgentHostDoor) GrantBoxFolder(string, string, string, bool) (applications.BoxGrants, error) {
	return applications.BoxGrants{Outcome: applications.OutcomeUnknown}, nil
}

// pictureStopPoll is how often the picture server looks for its stop file;
// it is an interval and bounds nothing.
const pictureStopPoll = 200 * time.Millisecond
