package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// Opt-in: OA_PERMISSION_REVIEW_SHOTS=<folder> renders the Panel's permission
// review page for the notifications fixture, then the page after Allow,
// through scripts/panel_screenshots.py into <folder>/review and
// <folder>/settled. The fixture operator is in-process; nothing reaches a
// runtime. The screenshot tool's "rights" slot serves the review page.
func TestPermissionReviewPageShots(t *testing.T) {
	dir := os.Getenv("OA_PERMISSION_REVIEW_SHOTS")
	if dir == "" {
		t.Skip("OA_PERMISSION_REVIEW_SHOTS=<folder> renders the permission review page")
	}
	p, _, _, c := reviewFixture(t)
	routes := p.routes("test-key")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/rights" {
			r = r.Clone(r.Context())
			q := r.URL.Query()
			q.Set("feature", c.Feature)
			q.Set("program", c.Program)
			r.URL.Path, r.URL.RawQuery = "/permission-review", q.Encode()
		}
		routes.ServeHTTP(w, r)
	}))
	defer server.Close()
	shoot := func(name string, extra ...string) {
		args := []string{"-3.12", "-X", "utf8", privateInput(t, "..", "scripts", "panel_screenshots.py"), "--run", "--panel-url", server.URL + "/?k=test-key",
			"--pages", "rights", "--platforms", "windows", "--scheme", "light", "--size", "1100x900", "--output-dir", filepath.Join(dir, name)}
		output, err := exec.Command("py", append(args, extra...)...).CombinedOutput()
		t.Logf("%s: %v\n%s", name, err, output)
	}
	shoot("review")
	// The same page with its details open.
	open := filepath.Join(t.TempDir(), "open-details.js")
	if err := os.WriteFile(open, []byte(`document.querySelectorAll('details').forEach(d=>d.open=true);`), 0600); err != nil {
		t.Fatal(err)
	}
	shoot("review-details", "--page-script", open)
	w := reviewRequest(t, p, "GET", "/permission-review?"+url.Values{"k": {"test-key"}, "feature": {c.Feature}, "program": {c.Program}}.Encode(), nil)
	var view permissionReviewView
	if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if w = reviewRequest(t, p, "POST", "/permission-review/choice", permissionReviewChoice{Context: view.Context, Shown: view.ID, Allow: true}); w.Code != http.StatusOK {
		t.Fatalf("allow %d %s", w.Code, w.Body)
	}
	t.Logf("allow: %s", w.Body)
	shoot("settled")
}
