package main

import (
	"context"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	fwire "github.com/openabstractions/abstraction-facade/go-core/go/abstraction/facade"
	"github.com/openabstractions/abstraction-identity/listen"
	"github.com/openabstractions/abstraction-router/go/hostedcatalogue"
)

// The Questions page names the person's own configured DeepSeek by its
// label, with no shipped declaration, and an app's source by its app.
func TestQuestionsPageNamesConfiguredAndAppSources(t *testing.T) {
	withoutOwnPrograms(t)
	b, err := hostedcatalogue.Select("deepseek")
	if err != nil {
		t.Fatal(err)
	}
	saved := readProviderDeclarations
	t.Cleanup(func() { readProviderDeclarations = saved })
	readProviderDeclarations = func(context.Context) []providerState {
		return []providerState{
			{DeclarationState: fwire.DeclarationState{DeclaredBy: "operator", Declaration: fwire.Declaration{Name: "deepseek",
				Host: &fwire.DeclarationHost{Hosted: true, Base: b.Base, Kind: b.Kind, Credential: b.Credential}}}},
			{DeclarationState: fwire.DeclarationState{Declaration: fwire.Declaration{Name: "comfy", Program: `C:\apps\comfy.exe`}}},
		}
	}
	const action = "abstraction.model/lookup"
	book, _, program := panelFirstUseRuntime(t, action)
	admit := func(key, resource string) string {
		slots := map[string]string{"program": program, "action": action, "resource": resource}
		record, _, err := book.AskApplicationFrom("runtime-scope", "runtime", key, asks.FirstUseKey, slots, listen.Seen{Why: "test"}, asks.Publisher{})
		if err != nil {
			t.Fatal(err)
		}
		return record.ID
	}
	configured := admit("first-use:deepseek", "deepseek")
	app := admit("first-use:comfy", "comfy")
	panel := (&servicePanel{}).handler("test-key")
	r := panelRequest(t, panel, "/questions?cursor=", nil)
	page := decodePanel[questionPage](t, r.Code, r.Body.Bytes())
	name := newProgramTitler(nil).name(program)
	for id, want := range map[string]string{
		configured: name + " wants to look up models at DeepSeek.",
		app:        name + " wants to look up models at the app \u201ccomfy\u201d.",
	} {
		if got := page.Sentences[id]; got != want {
			t.Errorf("sentence %q, want %q", got, want)
		}
	}
}
