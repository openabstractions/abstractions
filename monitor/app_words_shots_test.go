package main

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/grants"
)

// Opt-in: OA_APP_WORDS_SHOTS=<folder> renders Claude's and OpenCode's app
// pages with every kind of permission row an app holds, worded by
// presentRuleRows, through scripts/panel_screenshots.py. The page's runtime
// and facts reads are answered in the browser; nothing reaches a runtime.
func TestAppPageMessageWordsShots(t *testing.T) {
	dir := os.Getenv("OA_APP_WORDS_SHOTS")
	if dir == "" {
		t.Skip("OA_APP_WORDS_SHOTS=<folder> renders the app page's permission words")
	}
	apps, p := appPagePanel(t, false)
	names := &programTitler{providers: []providerState{{DeclarationState: fwire.DeclarationState{DeclaredBy: "installation",
		Declaration: fwire.Declaration{Name: "modelhost", Resources: []string{"profile:chat"}}}, Standing: productStanding()}}}
	code := func(c byte) string { return strings.Repeat(string(c), 64) }
	pages := map[string][]policyRuleView{
		"oa-claude-integration": {
			{Action: grants.ApplicationMessageAction, Resource: "app:oa-opencode-integration", Permit: true},
			{Action: grants.ApplicationMessageStartAction, Resource: "app:oa-opencode-integration/start:" + code('a'), Permit: true},
			{Action: grants.ApplicationMessageStartAction, Resource: "app:oa-opencode-integration/start:" + code('b'), Permit: true},
			{Action: grants.ApplicationReceiveAction, Resource: "app:oa-claude-integration", Permit: true},
			{Action: grants.CompleteAction, Resource: "host:modelhost", Permit: true},
		},
		"oa-opencode-integration": {
			{Action: grants.ApplicationMessageAction, Resource: "app:oa-claude-integration", Permit: true},
			{Action: grants.ApplicationMessageStartAction, Resource: "app:oa-claude-integration/start:" + code('c'), Permit: true},
			{Action: grants.ApplicationMessageFullToolsAction, Resource: "app:oa-claude-integration/chat/main", Permit: true},
			{Action: grants.ApplicationReceiveAction, Resource: "app:oa-opencode-integration", Permit: true},
			{Action: grants.CompleteAction, Resource: "host:modelhost", Permit: true},
			{Action: grants.ModelLookupAction, Resource: "*", Permit: true},
			{Action: grants.JobSubmitAction, Resource: "job:download", Permit: true},
			{Action: grants.ContentWriteAction, Resource: "output:image", Permit: true},
			{Action: grants.ContentReadAction, Resource: "output:image", Permit: true},
			{Action: grants.ContentWriteAction, Resource: "input:image", Permit: true},
		},
	}
	titles := map[string]string{"oa-claude-integration": "Claude", "oa-opencode-integration": "OpenCode"}
	server := httptest.NewServer(p.handler(appPageKey))
	defer server.Close()
	hide := filepath.Join(t.TempDir(), "connected.js")
	if err := os.WriteFile(hide, []byte(`var c=document.getElementById('app-connect-section');if(c)c.remove();`), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, rules := range pages {
		apps.entries[0].Descriptor.Name, apps.entries[0].Descriptor.Title = name, titles[name]
		facts := appFacts{Outcome: "page", RulesOutcome: "page", ActionPlain: rightsActionPlain, Rules: presentRuleRows(names, rules), Running: true,
			CallsOutcome: "page", Calls: []appCall{}, DefaultsOutcome: "page", Defaults: []appDefault{}, NotAllowed: []appNotAllowed{}}
		body, err := json.Marshal(facts)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range facts.Rules {
			t.Logf("%s: %q %q (%s %s)", name, row.Label, row.Caption, row.Action, row.Resource)
		}
		standIn := filepath.Join(t.TempDir(), "facts.js")
		script := `(function(){var real=window.fetch.bind(window);var facts=` + string(body) + `;
var ok=function(v){return Promise.resolve(new Response(JSON.stringify(v),{status:200,headers:{'Content-Type':'application/json'}}))};
window.fetch=function(path,opts){var r=String(path).split('?')[0];if(r.endsWith('/facts'))return ok(facts);if(r==='/runtime')return ok({});return real(path,opts)}})();`
		if err := os.WriteFile(standIn, []byte(script), 0o600); err != nil {
			t.Fatal(err)
		}
		args := []string{"-3.12", "-X", "utf8", privateInput(t, "..", "scripts", "panel_screenshots.py"), "--run", "--panel-url", server.URL + "/?k=" + appPageKey,
			"--pages", "app", "--app", name, "--platforms", "windows", "--scheme", "light", "--size", "1100x1100",
			"--output-dir", filepath.Join(dir, titles[name]), "--stand-in", standIn, "--page-script", hide}
		output, err := exec.Command("py", args...).CombinedOutput()
		t.Logf("%s: %v\n%s", name, err, output)
	}
}
