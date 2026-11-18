package main

import (
	"testing"

	fwire "github.com/openabstractions/abstraction-facade/go-core/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/grants"
	"github.com/openabstractions/abstraction-router/go/hostedcatalogue"
)

// A question names OpenAbstractions' own sources by their titles, an app's
// source by its app whatever it is called, and an unregistered source by
// its quoted name.
func TestQuestionWordsNameSourcesByTitle(t *testing.T) {
	shipped := fwire.ProductStandingProduct
	provider := func(name, program string, standing *fwire.ProductStanding) providerState {
		return providerState{DeclarationState: fwire.DeclarationState{Declaration: fwire.Declaration{Name: name, Program: program}}, Standing: standing}
	}
	b, err := hostedcatalogue.Select("deepseek")
	if err != nil {
		t.Fatal(err)
	}
	// The person's own DeepSeek, written by the Panel with no shipped standing.
	configured := provider("deepseek", programPath("oa", "panel.exe"), nil)
	configured.DeclaredBy = "operator"
	configured.Declaration.Host = &fwire.DeclarationHost{Hosted: true, Base: b.Base, Kind: b.Kind, Credential: b.Credential}
	names := &programTitler{
		registered: []fwire.ApplicationEntry{{Scope: fwire.ScopeLocal, Descriptor: fwire.ApplicationDescriptor{Name: "proxy", Title: "DeepSeek", Program: programPath("apps", "proxy.exe")}}},
		providers: []providerState{configured, provider("lmstudio", programPath("oa", "serve.exe"), &shipped),
			provider("lm-studio", programPath("oa", "serve.exe"), &shipped), provider("my-proxy", programPath("apps", "proxy.exe"), nil), provider("ollama", programPath("apps", "proxy.exe"), nil)},
	}
	cases := []struct{ action, resource, want string }{
		{grants.ModelLookupAction, "deepseek", "look up models at DeepSeek"},
		{grants.LendAction, "engine:lmstudio", "run its models in LM Studio"},
		{grants.LendAction, "engine:lm-studio", "run its models in LM Studio"},
		{grants.ModelLookupAction, "myregistry", "look up models at \u201cmyregistry\u201d"},
		{grants.ModelLookupAction, "my-proxy", "look up models at the app DeepSeek"},
		{grants.LendAction, "engine:ollama", "run its models in the app DeepSeek"},
	}
	for _, c := range cases {
		verb, object := plainFirstUseNamed(names, c.action, c.resource)
		if got := verb + " " + object; got != c.want {
			t.Errorf("%s on %s reads %q, want %q", c.action, c.resource, got, c.want)
		}
	}
}

// A message question names the receiving app by its title in every wording;
// an app this computer does not know keeps its quoted name.
func TestMessageQuestionNamesTheReceiverByTitle(t *testing.T) {
	names := &programTitler{registered: []fwire.ApplicationEntry{
		{Scope: fwire.ScopeLocal, Descriptor: fwire.ApplicationDescriptor{Name: "drawing", Title: "Drawing Desk", Program: programPath("apps", "drawing.exe")}},
	}}
	for resource, want := range map[string]string{
		"app:drawing":               "send tasks to Drawing Desk's chats",
		"app:oa-claude-integration": "send tasks to Claude's chats",
		"app:unknown":               "send tasks to \u201cunknown\u201d's chats",
	} {
		if got := firstUseRequestNamed(names, grants.ApplicationMessageAction, resource); got != want {
			t.Errorf("%s reads %q, want %q", resource, got, want)
		}
	}
}
