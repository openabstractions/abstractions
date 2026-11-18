package main

import (
	"context"
	"os/exec"
	"regexp"
	"strings"
	"testing"

	iclient "github.com/openabstractions/abstraction-inference/go/client"
)

// The daily budget belongs to the person: a hosted server an app added
// takes a new budget like one the person added.
func TestBudgetOfAnAppAddedHostedServer(t *testing.T) {
	presets, err := hostedPresets()
	if err != nil {
		t.Fatal(err)
	}
	operator := &presetFakeOperator{}
	operator.hosts = []iclient.HostState{{Entry: iclient.HostEntry{Name: "deepseek", Hosted: true, Kind: "openai-compatible",
		Base: "https://api.deepseek.com/v1", Credential: "deepseek", DeclaredBy: `C:\Apps\Editor\editor.exe`}}}
	if result, err := budgetPreset(context.Background(), operator, presets, "deepseek", 5_000_000); err != nil || result.Outcome != "applied" {
		t.Fatalf("budget %+v %v", result, err)
	}
}

// The Connect page lists a hosted server an app added, and the Services
// page reads a declarer word "app" as "an app".
func TestPagesListAppAddedHostedServers(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is unavailable")
	}
	items := regexp.MustCompile(`function connectItems\(\)\{.*`).FindString(connectScript)
	details := regexp.MustCompile(`function hostDetails\(e\)\{.*`).FindString(serversScript)
	if items == "" || details == "" {
		t.Fatal("connectItems or hostDetails not found")
	}
	script := "let connectPresets=[{id:'other',label:'Other'}],connectHosts=[{Entry:{Name:'lab',Hosted:true,Credential:'lab-key',Base:'https://lab.example/v1',Kind:'openai-compatible',DeclaredBy:'C:\\\\Apps\\\\editor.exe'}}];\n" +
		items + "\n" + details + "\n" +
		"const assert=require('node:assert/strict');\n" +
		"assert.ok(connectItems().some(i=>i.key==='server:lab'),'app-added server listed');\n" +
		"assert.equal(hostDetails({Base:'b',Profiles:['chat'],DeclaredBy:'app'}),'b · chat · registered by an app');\n"
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	command := exec.CommandContext(ctx, node, "-")
	command.Stdin = strings.NewReader(script)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
}
