package main

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
)

// TestAppPagePermissionsReadInWordsWithNamesInTechnicalDetails: the Claude
// manifest's requests read as the app's sentence and plain words on the app
// page; action names and resources stand only in Technical details.
func TestAppPagePermissionsReadInWordsWithNamesInTechnicalDetails(t *testing.T) {
	raw, err := os.ReadFile(privateInput(t, "..", "adopters", "claude", "manifest", "application-manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Title    string `json:"title"`
		Requests []struct{ Action, Resource, Purpose string }
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	m := &registration.Manifest{Name: "oa-claude-integration", Title: file.Title}
	for _, r := range file.Requests {
		resource, _ := json.Marshal(r.Resource)
		m.Requests = append(m.Requests, registration.RequestedPermission{Action: r.Action, Resource: string(resource), Purpose: r.Purpose})
	}
	page := appConnectGroup(&nativeApplications{manifest: m, revision: "r1"}, newProgramTitler(nil))
	words, technical, ok := strings.Cut(page, "Technical details")
	if !ok {
		t.Fatalf("no Technical details: %s", page)
	}
	for _, internal := range []string{"card:0", "app:oa-claude-integration", "Reserve lease", "long-poll", "abstraction."} {
		if strings.Contains(words, internal) {
			t.Fatalf("%q stands outside Technical details: %s", internal, words)
		}
	}
	if !strings.Contains(technical, "abstraction.resource/hold card:0") {
		t.Fatalf("Technical details lack the request: %s", technical)
	}
	if !strings.Contains(words, "Claude asks for permissions") {
		t.Fatalf("the app is not titled Claude: %s", words)
	}
}
