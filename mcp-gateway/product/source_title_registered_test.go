package product

import (
	"os"
	"path/filepath"
	"testing"
)

// A source reads by the title of the registered app that declared it: by
// its program, else by the caller the runtime recorded. A row the person
// entered reads by the list of things to add; a source whose app is gone
// keeps its last proven title. A program that merely names itself gets
// its quoted name.
func TestSourceTitlesComeFromRegistration(t *testing.T) {
	connector := filepath.Join(t.TempDir(), "oa-comfyui-connector.exe")
	provider := filepath.Join(t.TempDir(), "oa-comfyui-image-provider.exe")
	memory := &SourceTitleMemory{Path: filepath.Join(t.TempDir(), SourceTitleMemoryFile)}
	apps := AppTitles{
		ByProgram:  func(p string) string { return map[string]string{connector: "ComfyUI"}[p] },
		Listed:     func(n string) string { return map[string]string{"comfyui": "ComfyUI"}[n] },
		Remembered: memory.Title,
	}
	sources := []SourceRegistration{
		{Name: "comfyui-image", Program: provider, DeclaredBy: connector},
		{Name: "comfyui", DeclaredBy: "operator"},
		{Name: "lookalike", Program: provider, DeclaredBy: filepath.Join(t.TempDir(), "comfyui.exe")},
	}
	memory.Remember(ProvenSourceTitles(sources, apps))
	regs := RegisteredSources(sources, apps)
	for name, want := range map[string]string{
		"comfyui-image": "the app ComfyUI",
		"comfyui":       "the app ComfyUI",
		"lookalike":     "the app \u201clookalike\u201d",
	} {
		if got := SourceTitle(name, regs); got != want {
			t.Errorf("SourceTitle(%q) = %q, want %q", name, got, want)
		}
	}
	if _, err := os.Stat(memory.Path); err != nil {
		t.Fatalf("proven titles were not kept: %v", err)
	}

	// The app is removed: a fresh reader of the same file keeps the name.
	gone := AppTitles{Remembered: (&SourceTitleMemory{Path: memory.Path}).Title}
	if got := SourceTitle("comfyui-image", RegisteredSources(sources[:1], gone)); got != "the app ComfyUI" {
		t.Errorf("after removal the source reads %q", got)
	}
	// Another program that later declares the same name reads quoted.
	other := filepath.Join(t.TempDir(), "other.exe")
	reused := []SourceRegistration{{Name: "comfyui-image", Program: other, DeclaredBy: other}}
	if got := SourceTitle("comfyui-image", RegisteredSources(reused, gone)); got != "the app \u201ccomfyui-image\u201d" {
		t.Errorf("a reused name reads %q", got)
	}
	// The caller proved the title: another caller declaring the same
	// program path reads quoted.
	sameProgram := []SourceRegistration{{Name: "comfyui-image", Program: provider, DeclaredBy: other}}
	if got := SourceTitle("comfyui-image", RegisteredSources(sameProgram, gone)); got != "the app \u201ccomfyui-image\u201d" {
		t.Errorf("another caller of the same program reads %q", got)
	}
	// A program calling itself comfyui is no row the person entered.
	claimed := []SourceRegistration{{Name: "comfyui", Program: provider, DeclaredBy: provider}}
	if got := SourceTitle("comfyui", RegisteredSources(claimed, AppTitles{Listed: apps.Listed})); got != "the app \u201ccomfyui\u201d" {
		t.Errorf("a self-named program reads %q", got)
	}
}
