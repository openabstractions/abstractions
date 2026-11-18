package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
)

// TestStorageRecheckShots captures the Storage page's removal states
// headless: a row still checking on first open, the same row removable
// after the page's own second check, and a confirmed Remove waiting for
// the runtime's fresh pair. It runs when OA_STORAGE_SHOTS names a folder.
func TestStorageRecheckShots(t *testing.T) {
	directory := os.Getenv("OA_STORAGE_SHOTS")
	if directory == "" {
		t.Skip("OA_STORAGE_SHOTS names the folder for the Storage page screenshots")
	}
	home := t.TempDir()
	for _, name := range []string{"USERPROFILE", "HOME", "LOCALAPPDATA", "APPDATA"} {
		t.Setenv(name, filepath.Join(home, name))
	}
	fixture := storagePageFixtureHandler()
	ticket := "sha256:" + "a1b2c3d4e5f6a7b8c9d0e1f2a3b4c5d6e7f8a9b0c1d2e3f4a5b6c7d8e9f0a1b2" + "." + "b0b1b2b3b4b5b6b7b8b9babbbcbdbebfc0c1c2c3c4c5c6c7c8c9cacbcccdcecf" + "." + "0123456789abcdef0123456789abcdef" + "." + "4102444800000000000" + "." + "d0d1d2d3d4d5d6d7d8d9dadbdcdddedfe0e1e2e3e4e5e6e7e8e9eaebecedeeef"
	var listed atomic.Int32
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/storage/candidates":
			row := storageRemovalRow{Name: "Qwen3-8B-Q4_K_M.gguf", Kind: "model", Bytes: 5 << 30}
			if listed.Add(1) > 1 {
				row.Ready, row.Target = true, ticket
			}
			panelJSON(w, map[string]any{"rows": []storageRemovalRow{row}, "recheck_ms": 1500})
		case "/storage/remove":
			<-r.Context().Done()
		default:
			fixture.ServeHTTP(w, r)
		}
	})
	server := httptest.NewServer(handler)
	defer server.Close()
	script := func(name, body string) string {
		path := filepath.Join(t.TempDir(), name+".js")
		if err := os.WriteFile(path, []byte(`(()=>{const ready=window.oaReady;window.oaReady=()=>{};document.documentElement.dataset.ready='fixture';const done=()=>{if(ready){window.oaReady=ready;ready()}else document.documentElement.dataset.ready='1'};`+body+`})()`), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	shots := []struct{ name, script string }{
		{"checking", script("checking", `setTimeout(done,300)`)},
		{"removable", script("removable", `const timer=setInterval(()=>{const b=document.querySelector('#storage-models-rows button');if(!b)return;clearInterval(timer);setTimeout(done,200)},50)`)},
		{"waiting", script("waiting", `const timer=setInterval(()=>{const b=document.querySelector('#storage-models-rows button');if(!b)return;clearInterval(timer);b.click();setTimeout(()=>{document.querySelector('#storage-models-rows button.oa-primary').click();setTimeout(done,300)},200)},50)`)},
	}
	for _, shot := range shots {
		listed.Store(0)
		args := []string{"-3.12", privateInput(t, "..", "scripts", "panel_screenshots.py"), "--run", "--panel-url", server.URL + "/?k=test-key",
			"--pages", "storage", "--platforms", "windows", "--scheme", "light", "--size", "1100x900", "--output-dir", filepath.Join(directory, shot.name),
			"--page-script", shot.script}
		output, err := exec.CommandContext(t.Context(), "py", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("%s screenshot: %v\n%s", shot.name, err, output)
		}
	}
}
