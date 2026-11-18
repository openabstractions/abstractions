package product

import (
	"path/filepath"
	"strings"
	"testing"

	router "github.com/openabstractions/abstraction-router/go"
	"github.com/openabstractions/abstraction-router/go/hostedcatalogue"
)

// OpenAbstractions' own sources read by their shipped title alone; every
// source an app registered names its app, whatever it is called; a source
// nobody registered, or any source while registrations cannot be read,
// reads as its quoted name ("").
func TestRegisteredSourceNamesItsApp(t *testing.T) {
	if err := router.LoadHostKinds(filepath.Join("..", "..", "installer", "engines", router.HostKindsFile)); err != nil {
		t.Fatal(err)
	}
	regs := RegisteredSources([]SourceRegistration{
		{Name: "lmstudio", Shipped: true}, {Name: "lm-studio", Shipped: true}, {Name: "deepseek", Shipped: true},
		{Name: "openrouter", Shipped: true}, {Name: "openai", Shipped: true},
		{Name: "comfy", Program: "comfy.exe"}, {Name: "my-proxy", Program: "proxy.exe"},
		{Name: "ollama", Program: "fake.exe"}, {Name: "fancy", Program: "fancy.exe"}, {Name: "blank", Program: "blank.exe"},
	}, AppTitles{ByProgram: func(program string) string {
		return map[string]string{"comfy.exe": "ComfyUI", "proxy.exe": "DeepSee\u043a", "fake.exe": "Official DeepSeek",
			"fancy.exe": "My\n\n  App\u200b " + strings.Repeat("x", 60), "blank.exe": "\u201c\u201d\n"}[program]
	}})
	regs.ByName["studio"] = appSource{Title: "Studio Server", App: "Studio"}
	regs.ByName["same"] = appSource{Title: " Studio ", App: "Studio"}
	for name, want := range map[string]string{
		"hf": "Hugging Face", "huggingface": "Hugging Face", "lmstudio": "LM Studio", "lm-studio": "LM Studio",
		"deepseek": "DeepSeek", "openrouter": "OpenRouter", "openai": "OpenAI",
		"comfy":    "the app ComfyUI",
		"my-proxy": "the app DeepSee\u043a",
		"ollama":   "the app Official DeepSeek",
		"fancy":    "the app My App " + strings.Repeat("x", 32) + "\u2026",
		"blank":    "the app \u201cblank\u201d",
		"studio":   "Studio Server in the app Studio",
		"same":     "the app Studio",
		"nobody":   "",
	} {
		if got := SourceTitle(name, regs); got != want {
			t.Errorf("SourceTitle(%q) = %q, want %q", name, got, want)
		}
	}
	if got := SourceTitle("deepseek", SourceRegistrations{Unreadable: true}); got != "" {
		t.Errorf("unreadable registrations read deepseek as %q", got)
	}
}

// A hosted service reads by its label only when the person set it up with
// its exact preset binding; an app's reads in that app, and an unresolved
// writer's in an unknown app.
func TestConfiguredHostedServiceReadsByLabel(t *testing.T) {
	b, err := hostedcatalogue.Select("deepseek")
	if err != nil {
		t.Fatal(err)
	}
	exact := HostedService("deepseek", true, b.Base, b.Kind, b.Credential)
	if !exact || HostedService("deepseek", true, "https://example.invalid", b.Kind, b.Credential) {
		t.Fatal("the preset binding test does not hold")
	}
	apps := AppTitles{ByName: func(name string) string { return map[string]string{"proxy": "Proxy"}[name] }}
	for _, c := range []struct {
		declarer string
		exact    bool
		want     string
	}{
		{"operator", true, "DeepSeek"},
		{"openabstractions", true, "DeepSeek"},
		{"operator", false, ""},
		{"app:proxy", true, "DeepSeek in the app Proxy"},
		{"app", true, "DeepSeek in an unknown app"},
		{"app:gone", true, "DeepSeek in an unknown app"},
	} {
		regs := RegisteredSources([]SourceRegistration{{Name: "deepseek", Hosted: true, Exact: c.exact, Declarer: c.declarer}}, apps)
		if got := SourceTitle("deepseek", regs); got != c.want {
			t.Errorf("declarer %q exact %v reads %q, want %q", c.declarer, c.exact, got, c.want)
		}
	}
}

// The Panel and the Presenter set hosted services up for the person; no
// other component does.
func TestOwnHostWritersAreThePanelAndPresenter(t *testing.T) {
	for component, want := range map[string]bool{"oa:panel": true, "oa:presenter": true, "oa:mcp": false, "oa:cli": false, "": false} {
		if OwnHostWriter(component) != want {
			t.Errorf("OwnHostWriter(%q) = %v", component, !want)
		}
	}
}
