package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/grants"
)

// TestEveryRightsJSONActionHasWords reads every service's RIGHTS.json and
// fails for an action whose Panel words would show an identifier, a
// start code or a word with an underscore.
func TestEveryRightsJSONActionHasWords(t *testing.T) {
	privateInput(t, "..", "openabstractions-flat", "abstraction-download", "RIGHTS.json")
	files, err := filepath.Glob(filepath.Join("..", "openabstractions-flat", "*", "RIGHTS.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no RIGHTS.json files found: %v", err)
	}
	seen := 0
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var doc struct {
			Definitions []struct {
				Definition struct {
					Action string `json:"action"`
				} `json:"definition"`
			} `json:"definitions"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		for _, d := range doc.Definitions {
			action := d.Definition.Action
			seen++
			words := rightsActionPlain[action]
			if words == "" || strings.ContainsAny(words, "_/:") || strings.Contains(words, "abstraction") {
				t.Errorf("%s: action %q reads %q on an app's page", filepath.Base(filepath.Dir(file)), action, words)
			}
		}
	}
	if seen == 0 {
		t.Fatal("no actions read")
	}
}

// TestMessageRulesReadInWordsAndFoldTheirStartCode words the message, start
// and name rules with the other app's title and folds two start rules that
// differ only in their start code into one row.
func TestMessageRulesReadInWordsAndFoldTheirStartCode(t *testing.T) {
	code := func(c byte) string { return strings.Repeat(string(c), 64) }
	rules := []policyRuleView{
		{Action: grants.ApplicationMessageAction, Resource: "app:oa-claude-integration", Permit: true},
		{Action: grants.ApplicationMessageStartAction, Resource: "app:oa-claude-integration/start:" + code('a'), Permit: true},
		{Action: grants.ApplicationMessageStartAction, Resource: "app:oa-claude-integration/start:" + code('b'), Permit: true},
		{Action: grants.ApplicationReceiveAction, Resource: "app:oa-opencode-integration", Permit: true},
	}
	rows := presentRuleRows(nil, rules)
	if len(rows) != 3 {
		t.Fatalf("rows = %d, want 3: %+v", len(rows), rows)
	}
	want := []string{"Send messages to Claude", "Give Claude tasks in Claude chats", "Receive messages as OpenCode"}
	for i, row := range rows {
		if row.Label != want[i] {
			t.Errorf("row %d label = %q, want %q", i, row.Label, want[i])
		}
	}
	if len(rows[1].Also) != 1 {
		t.Errorf("start rows not folded: %+v", rows[1])
	}
}
