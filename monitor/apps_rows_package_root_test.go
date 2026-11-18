package main

import (
	"context"
	"encoding/json"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations/releases"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// The Diffusers Image package places pytorchd.exe in its own root,
// tools\engines\pytorch. Apps offers it in Add more only while neither that
// root nor the tools folder holds the program.
func TestAnEngineInItsPackageRootIsNotOfferedAgain(t *testing.T) {
	root := t.TempDir()
	savedPath, savedStates := appCatalogPath, appStates
	t.Cleanup(func() { appCatalogPath, appStates = savedPath, savedStates })
	appCatalogPath = func() (string, error) { return filepath.Join(root, "catalog", releases.InstalledTableName), nil }
	appStates = func(context.Context) ([]applications.ApplicationConnection, error) { return nil, nil }
	engine, ok := product.EngineInstallerOf("pytorch")
	if !ok {
		t.Fatal("no Diffusers Image installer")
	}
	list := `{"serial":1,"entries":[{"application":"pytorch","title":"` + engine.Title + `","kind":"engine","download":"https://example.test/pytorch","installer_url":"https://example.test/pytorch.exe"}]}`
	offered := func() bool {
		t.Helper()
		r := downloadsRequest(t, (&servicePanel{}).handler("test-key"), "GET", "/apps/rows", "")
		var page appsRowsPage
		if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &page) != nil {
			t.Fatalf("%d %s", r.Code, r.Body)
		}
		return slices.ContainsFunc(page.More, func(row appsRow) bool { return row.Application == "pytorch" })
	}
	for path, text := range map[string]string{filepath.Join(root, "catalog", releases.InstalledTableName): list} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, catalogDoc(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if !offered() {
		t.Fatal("Diffusers Image is not offered on a computer without it")
	}
	program := filepath.Join(root, "tools", "engines", "pytorch", engine.Program)
	if err := os.MkdirAll(filepath.Dir(program), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(program, []byte("engine"), 0o600); err != nil {
		t.Fatal(err)
	}
	if offered() {
		t.Fatal("Diffusers Image installed in its package root is offered again")
	}
}
