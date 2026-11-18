package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// Agent-ux 2026-11-22, Permissions: an app's page and the Permissions page
// word a saved permission alike, a device hold names the device it uses
// ("Use the graphics card"), and the rows on both pages read through the
// one shared oaRuleWords.
func TestPermissionWordsAreSharedAndPlain(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is required for the Panel script")
	}
	script := strings.TrimSuffix(strings.TrimPrefix(plainScript, "<script>"), "</script>")
	fixture := `const vm=require('node:vm'),assert=require('node:assert/strict'),fs=require('node:fs');
const context=vm.createContext({console,document:{documentElement:{dataset:{}},getElementById(){return null},addEventListener(){}},window:{},location:{search:''}});
context.window=context;vm.runInContext(fs.readFileSync(0,'utf8'),context);
const words=(phrase,rule)=>JSON.parse(vm.runInContext('JSON.stringify(oaRuleWords('+JSON.stringify(phrase)+','+JSON.stringify(rule)+'))',context));
const hold=resource=>({Action:'abstraction.resource/hold',Resource:resource});
assert.deepEqual(words('Hold a device resource',hold('card:0')),{label:'Use the graphics card',caption:''});
assert.deepEqual(words('Hold a device resource',hold('card:1')),{label:'Use graphics card 2',caption:''});
assert.deepEqual(words('Hold a device resource',hold('memory')),{label:'Use memory',caption:''});
assert.deepEqual(words('Hold a device resource',hold('awake')),{label:'Keep this PC awake',caption:''});
assert.deepEqual(words('Look up models',{Action:'abstraction.model/lookup',Resource:'card:0',Expired:true}),{label:'Look up models',caption:'Graphics card · Expired'});
assert.deepEqual(words('Read stored content',{Action:'abstraction.storage/content.read',Resource:'sha256:ab'}),{label:'Read stored content',caption:'Stored content'});
`
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, node, "-e", fixture)
	command.Stdin = strings.NewReader(script)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, output)
	}
	// Both pages draw their rule rows through oaRuleWords.
	if !strings.Contains(appPageScript, "oaRuleWords(") || !strings.Contains(rightsPageScriptForWords(), "oaRuleWords(") {
		t.Fatal("an app's page or the Permissions page words its rules apart from oaRuleWords")
	}
}

// rightsPageScriptForWords is the Permissions page's markup and script.
func rightsPageScriptForWords() string { return rightsPage }

// The elevated-callers switch reads as a plain statement with its caption,
// and the threat model quotes the exact label.
func TestElevatedCallersSwitchReadsAsAStatement(t *testing.T) {
	view := presentDefault(rwire.AccountDefault{Name: "elevated-callers", On: true})
	if view.Label != "Programs run as administrator can do everything without asking" || view.Caption != "Every action through OpenAbstractions, except a script using a model. Activity shows each program that did." {
		t.Fatalf("elevated-callers: %+v", view)
	}
	if encoded, _ := json.Marshal(view); !strings.Contains(string(encoded), `"Caption":"Every action through OpenAbstractions, except a script using a model. Activity shows each program that did."`) {
		t.Fatalf("the caption does not reach the page: %s", encoded)
	}
}

// The website publishes separately; its exact label quote is checked in the
// private workspace while the Panel's own wording check runs everywhere.
func TestThreatModelQuotesElevatedCallersSwitch(t *testing.T) {
	view := presentDefault(rwire.AccountDefault{Name: "elevated-callers", On: true})
	raw, err := os.ReadFile(privateInput(t, "..", "openabstractions-flat", "openabstractions.github.io", "threat-model.html"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `The switch "`+view.Label+`" on the Permissions page`) {
		t.Fatal("the threat model does not quote the switch's label")
	}
}

// Assistant identity shows on agent apps only (ruling 2026-11-28
// adopters-declared-only 2.1): the core's own connectors and the Claude and
// Codex agents they connect, an app whose kept Panel manifest declares an
// agent section, and an app whose enrollment reads pending or enrolled.
// OpenCode is an agent only by its declaration or its enrollment, and the
// enrollment is read only when the others do not decide.
func TestAssistantIdentityOnlyOnAgentApps(t *testing.T) {
	declares := &registrationwire.PanelManifest{Name: "example", Panel: &registrationwire.PanelDeclaration{Sections: []registrationwire.PanelSection{
		{ID: "assistant", Title: "Assistant", Kind: registrationwire.PanelSectionKindAgent}}}}
	status := &registrationwire.PanelManifest{Name: "example", Panel: &registrationwire.PanelDeclaration{Sections: []registrationwire.PanelSection{
		{ID: "state", Title: "State", Kind: registrationwire.PanelSectionKindStatus, Context: "main"}}}}
	state := func(s applications.AgentEnrollmentState) func() *applications.AgentEnrollment {
		return func() *applications.AgentEnrollment { return &applications.AgentEnrollment{State: s} }
	}
	unread := func() *applications.AgentEnrollment { t.Error("the enrollment was read"); return nil }
	failed := func() *applications.AgentEnrollment { return nil }
	for _, tc := range []struct {
		name       string
		panel      *registrationwire.PanelManifest
		enrollment func() *applications.AgentEnrollment
		want       bool
	}{
		{"oa-claude-integration", nil, unread, true},
		{"oa-codex-integration-0123", nil, unread, true},
		{"example", declares, unread, true},
		{"example", status, state(applications.AgentEnrollmentStatePending), true},
		{"example", nil, state(applications.AgentEnrollmentStateEnrolled), true},
		{"example", nil, state(applications.AgentEnrollmentStateNone), false},
		{"claude", nil, unread, true},
		{"codex", nil, unread, true},
		{"opencode", nil, state(applications.AgentEnrollmentStateNone), false},
		{"opencode", nil, failed, false},
		{"opencode", declares, unread, true},
		{"opencode", nil, state(applications.AgentEnrollmentStateEnrolled), true},
		{"comfyui", nil, nil, false},
	} {
		if got := appIsAgent(tc.name, tc.panel, tc.enrollment); got != tc.want {
			t.Errorf("%s: agent %v, want %v", tc.name, got, tc.want)
		}
	}
	apps, p := appPagePanel(t, true)
	doc := appPageGet(t, p, "/app/example?k="+appPageKey).Body.String()
	if strings.Contains(doc, "Assistant identity") || strings.Contains(doc, "app-agent-identity") {
		t.Fatal("a non-assistant app shows Assistant identity")
	}
	// The app page shows no Assistant identity, also for a kept assistant.
	p.setupApps = &sectionsEnrollment{appPageDirectory: apps, state: applications.AgentEnrollmentStateEnrolled}
	doc = appPageGet(t, p, "/app/example?k="+appPageKey).Body.String()
	if strings.Contains(doc, "Assistant identity") {
		t.Fatal("an enrolled app shows Assistant identity on its page")
	}
}
