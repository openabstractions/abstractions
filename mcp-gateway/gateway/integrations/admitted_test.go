package integrations

import (
	"runtime"
	"testing"
)

// Only a held integration name with its own image file reads as the app, and
// only "OpenAbstractions for <App>" under that name is the integration's own
// title.
func TestOwnTitleBelongsToAdmittedNamesOnly(t *testing.T) {
	leaf := "oa-claude-integration"
	if runtime.GOOS == "windows" {
		leaf += ".exe"
	}
	helper := "/x/helpers/" + leaf
	if title, ok := AdmittedTitle("oa-claude-integration", helper); !ok || title != "Claude" {
		t.Fatalf("helper reads %q %v", title, ok)
	}
	if title, ok := AdmittedTitle("claude", "/x/claude"); !ok || title != "Claude" {
		t.Fatalf("entry name reads %q %v", title, ok)
	}
	for _, c := range []struct{ name, program string }{
		{"oa-claude-integration", "/x/helpers/other.exe"},
		{"stranger", helper},
		{"", helper},
	} {
		if _, ok := AdmittedTitle(c.name, c.program); ok {
			t.Fatalf("%+v admitted", c)
		}
	}
	if !OwnTitle("oa-claude-integration", helper, "OpenAbstractions for Claude") {
		t.Fatal("own title refused")
	}
	for _, c := range []struct{ name, title string }{
		{"oa-claude-integration", "OpenAbstractions for Codex"},
		{"oa-claude-integration", "OpenAbstractions"},
		{"stranger", "OpenAbstractions for Claude"},
	} {
		if OwnTitle(c.name, helper, c.title) {
			t.Fatalf("%+v owns the title", c)
		}
	}
}
