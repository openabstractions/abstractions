package main

import (
	asksapi "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"

	"strings"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	askclient "github.com/openabstractions/abstraction-asks/go/client"
)

// A first-use question a browser extension's call raised names the extension
// beside its browser in its heading, says in one sentence that the name comes
// from the browser and is unverified, and keeps the extension's origin and
// where the answer applies behind Show details (inference ruling 39). The
// question's target stays the browser program.
func TestAnExtensionFirstUsePopupNamesTheExtensionInItsBrowser(t *testing.T) {
	chrome := `C:\Program Files\Google\Chrome\Application\chrome.exe`
	display := asks.ExtensionDisplay{Origin: "chrome-extension://jfgfiigpkhlkbnfnbobbkinehhfdhndo", Title: "Page Assist", Browser: "Chrome"}
	record := firstUseFixture("extension", chrome, "abstraction.inference/complete", "host:lmstudio")
	record.Asker = display.Name()
	permission := &askclient.PermissionRequest{Targets: []askclient.PermissionTarget{{Account: "account", Program: chrome, Action: "abstraction.inference/complete", Resource: "host:lmstudio"}}}
	retained := &asksapi.CatalogueContent{Slots: display.Slots(), Permission: permission}
	view := trayQuestionViewForContent(record, trayPublisher{Prompt: true}, permission, "", retained)
	if want := "Allow Page Assist in Chrome to use AI models?"; view.Instruction != want {
		t.Fatalf("heading %q, want %q", view.Instruction, want)
	}
	if !strings.Contains(view.Content, "The name Page Assist comes from Chrome and is not verified.") {
		t.Fatalf("body %q", view.Content)
	}
	for _, detail := range []string{"Extension: chrome-extension://jfgfiigpkhlkbnfnbobbkinehhfdhndo", "Program: " + chrome,
		"Applies to Chrome and the extensions you added in OpenAbstractions."} {
		if !strings.Contains(view.Details, detail) {
			t.Fatalf("details lack %q:\n%s", detail, view.Details)
		}
	}
	// An extension whose record could not be read is "an extension" in its
	// browser.
	unnamed := asks.ExtensionDisplay{Origin: display.Origin, Browser: "Chrome"}
	view = trayQuestionViewForContent(record, trayPublisher{Prompt: true}, permission, "", &asksapi.CatalogueContent{Slots: unnamed.Slots(), Permission: permission})
	if !strings.HasPrefix(view.Instruction, "Allow an extension in Chrome to ") || !strings.Contains(view.Content, "Chrome has no readable name for this extension.") {
		t.Fatalf("unnamed heading %q body %q", view.Instruction, view.Content)
	}
	// Only the person answers it.
	if !asks.PersonOnly(asks.Record{Key: asks.FirstUseKey, Content: retained}) {
		t.Fatal("an extension's question is open to delegated answering")
	}
}
