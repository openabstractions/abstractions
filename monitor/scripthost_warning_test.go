package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/grants"
	iclient "github.com/openabstractions/abstraction-inference/go/client"
	rightsclient "github.com/openabstractions/abstraction-rights/go/client"
)

// Ruling 40 (2026-11-24): the Permissions page repeats the script-host
// warning beside an Allow that lets a script host use the person's models,
// and a key minted for a script host carries it when it is shown. Every other
// rule and key carries none.
func TestScriptHostWarningOnRulesAndKeys(t *testing.T) {
	rule := func(program, action string, permit bool) policyRuleView {
		return policyRuleView{Subject: rightsclient.Subject{Account: "S-1-5-21-1", Program: program}, Action: action, Resource: "host:ollama", Permit: permit}
	}
	const python = "This covers every Python script, including ones you run later."
	for _, c := range []struct {
		name string
		r    policyRuleView
		want string
	}{
		{"python allow", rule(`C:\Python312\python.exe`, grants.CompleteAction, true), python},
		{"curl allow", rule(`C:\Windows\System32\curl.exe`, grants.CompleteAction, true), "This covers every curl script, including ones you run later."},
		{"python block", rule(`C:\Python312\python.exe`, grants.CompleteAction, false), ""},
		{"python lookup", rule(`C:\Python312\python.exe`, grants.ModelLookupAction, true), ""},
		{"ordinary allow", rule(`C:\Program Files\Editor\editor.exe`, grants.CompleteAction, true), ""},
	} {
		if got := scriptHostRuleWarning(c.r); got != c.want {
			t.Errorf("%s: warning %q, want %q", c.name, got, c.want)
		}
	}

	shown := func(issued iclient.KeyIssued) map[string]any {
		raw, err := json.Marshal(mintedKeyView(issued))
		if err != nil {
			t.Fatal(err)
		}
		var view map[string]any
		if err := json.Unmarshal(raw, &view); err != nil {
			t.Fatal(err)
		}
		return view
	}
	issued := iclient.KeyIssued{Outcome: iclient.EditOutcomeApplied, Key: "oalk_once", Record: &iclient.LocalKey{Program: "/usr/bin/python3", State: iclient.KeyStateActive}}
	view := shown(issued)
	if view["Warning"] != python || view["Key"] != "oalk_once" || view["Outcome"] != "applied" {
		t.Fatalf("a key minted for Python: %v", view)
	}
	issued.Record.Program = `C:\Program Files\Editor\editor.exe`
	if view := shown(issued); view["Warning"] != nil || view["Key"] != "oalk_once" {
		t.Fatalf("a key minted for an ordinary program: %v", view)
	}
	if view := shown(iclient.KeyIssued{Outcome: iclient.EditOutcomeConflict}); view["Warning"] != nil {
		t.Fatalf("a refused mint: %v", view)
	}
	if !strings.Contains(registryPage, "r.Warning?' '+r.Warning:''") {
		t.Fatal("the key status line does not show the warning")
	}
	if !strings.Contains(rightsPage, "if(r.Warning){") {
		t.Fatal("the Permissions page does not show a rule's warning")
	}
}
