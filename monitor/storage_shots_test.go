package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// storagePageFixtureHandler serves the real Panel with the Storage page's
// reads answered by one fixed state: two apps' shares, a model file ready
// to remove and an unused file still being checked. Nothing reaches a
// runtime.
func storagePageFixtureHandler() http.Handler {
	base := (&servicePanel{}).handler("test-key")
	ticket := "sha256:" + "a1b2c3d4e5f6a7b8c9d0e1f2a3b4c5d6e7f8a9b0c1d2e3f4a5b6c7d8e9f0a1b2" + "." + "b0b1b2b3b4b5b6b7b8b9babbbcbdbebfc0c1c2c3c4c5c6c7c8c9cacbcccdcecf" + "." + "0123456789abcdef0123456789abcdef" + "." + "4102444800000000000" + "." + "d0d1d2d3d4d5d6d7d8d9dadbdcdddedfe0e1e2e3e4e5e6e7e8e9eaebecedeeef"
	routes := map[string]any{
		"/runtime": map[string]any{},
		"/storage/usage": storageUsageView{Outcome: "available", Free: 182 << 30, Floor: 1 << 30, Apps: []storageAppUsage{
			{Program: `C:\Program Files\ComfyUI\ComfyUI.exe`, Title: "ComfyUI", Bytes: 3 << 30, Objects: 14},
			{Program: `C:\Users\person\AppData\Local\Programs\opencode\opencode.exe`, Title: "OpenCode", Bytes: 48 << 20, Objects: 3},
			{Program: `C:\Program Files\Krita\bin\krita.exe`, Title: "Krita", Bytes: 6 << 20, Objects: 1}}},
		"/storage/candidates": map[string]any{"rows": []storageRemovalRow{
			{Name: "Qwen3-8B-Q4_K_M.gguf", Kind: "model", Bytes: 5 << 30, Ready: true, Target: ticket},
			{Name: "flux1-schnell-Q8_0.gguf", Kind: "model", Bytes: 12 << 30, Ready: true, Target: ticket},
			{Name: "Stored file", Kind: "file", Bytes: 2 << 20}}},
		"/storage/inventory": storageInventoryView{Classes: []storageContentBytes{{Class: "data", Bytes: 17 << 30}, {Class: "tmp", Bytes: 120 << 20}, {Class: "cache", Bytes: 2 << 20}},
			Disk: &setupDisk{Volume: "C:", FreeBytes: 182 << 30}, Large: []storageInventoryItem{}, Matches: []storageInventoryItem{}},
		"/storage/logs":   map[string]any{"outcome": "available", "usage": map[string]any{"retained_bytes": 64 << 20, "max_use": 4 << 30, "max_retention_ms": 2592000000}},
		"/settings/typed": map[string]any{"snapshot": map[string]any{"revision": "r1", "entries": []any{}}},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if reply, ok := routes[r.URL.Path]; ok && r.Method == http.MethodGet {
			panelJSON(w, reply)
			return
		}
		base.ServeHTTP(w, r)
	})
}

// TestStoragePageShots captures the Storage page in light and dark through
// scripts/panel_screenshots.py, with each app's share and then with a
// Remove confirmation open. It runs when OA_STORAGE_SHOTS names a folder,
// and keeps the person's folders inside the test's own temporary home.
func TestStoragePageShots(t *testing.T) {
	directory := os.Getenv("OA_STORAGE_SHOTS")
	if directory == "" {
		t.Skip("OA_STORAGE_SHOTS names the folder for the Storage page screenshots")
	}
	home := t.TempDir()
	for _, name := range []string{"USERPROFILE", "HOME", "LOCALAPPDATA", "APPDATA"} {
		t.Setenv(name, filepath.Join(home, name))
	}
	server := httptest.NewServer(storagePageFixtureHandler())
	defer server.Close()
	confirm := filepath.Join(t.TempDir(), "storage-confirm.js")
	if err := os.WriteFile(confirm, []byte(`(()=>{const ready=window.oaReady;window.oaReady=()=>{};document.documentElement.dataset.ready='fixture';const timer=setInterval(()=>{const rows=document.getElementById('storage-models-rows');const button=rows&&rows.querySelector('button');if(!button)return;clearInterval(timer);button.click();setTimeout(()=>{if(ready){window.oaReady=ready;ready()}else document.documentElement.dataset.ready='1'},300)},50)})()`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, shot := range []struct{ name, script string }{{"usage", ""}, {"confirm", confirm}} {
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
		args := []string{"-3.12", privateInput(t, "..", "scripts", "panel_screenshots.py"), "--run", "--panel-url", server.URL + "/?k=test-key",
			"--pages", "storage", "--platforms", "windows", "--scheme", "both", "--size", "1100x900", "--output-dir", filepath.Join(directory, shot.name)}
		if shot.script != "" {
			args = append(args, "--page-script", shot.script)
		}
		output, err := exec.CommandContext(ctx, "py", args...).CombinedOutput()
		cancel()
		if err != nil {
			t.Fatalf("%s screenshot: %v\n%s", shot.name, err, output)
		}
		t.Log(string(output))
	}
}
