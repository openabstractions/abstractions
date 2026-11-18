package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// A question the runtime raises names a server by the app that declared
// it: by the caller it recorded, by the list of things to add for a row the
// person entered, and by its quoted name for a program that names itself.
func TestQuestionNamesTheServersDeclaringApp(t *testing.T) {
	dir := t.TempDir()
	connector := filepath.Join(dir, "oa-comfyui-connector.exe")
	provider := filepath.Join(dir, "oa-comfyui-image-provider.exe")
	catalog := filepath.Join(dir, "catalog", "releases.json")
	if err := os.MkdirAll(filepath.Dir(catalog), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(catalog, []byte(`{"catalog":{"entries":[{"application":"comfyui","title":"ComfyUI"}]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	sources := []product.SourceRegistration{
		{Name: "comfyui-image", Program: provider, DeclaredBy: connector},
		{Name: "comfyui", DeclaredBy: "operator"},
		{Name: "lookalike", Program: provider, DeclaredBy: provider},
	}
	r := &runtimeRights{
		sourceRegistrations: func(context.Context) ([]product.SourceRegistration, bool) { return sources, true },
		sourceAppTitles: func(context.Context, func(error)) product.AppTitles {
			return product.AppTitles{
				ByProgram: func(p string) string { return map[string]string{connector: "ComfyUI"}[p] },
				Listed:    func(name string) string { return product.ListedAppTitle(catalog, name) },
			}
		},
		sourceTitleMemory: &product.SourceTitleMemory{Path: filepath.Join(dir, product.SourceTitleMemoryFile)},
	}
	for name, want := range map[string]string{
		"comfyui-image": "the app ComfyUI",
		"comfyui":       "the app ComfyUI",
		"lookalike":     "the app \u201clookalike\u201d",
	} {
		if got := r.sourceTitle(t.Context(), name); got != want {
			t.Errorf("sourceTitle(%q) = %q, want %q", name, got, want)
		}
	}
}
