package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
)

// The Codex connection page leads to the shared app page of its
// integration, and a call of an older page still open answers 410 with one
// plain sentence.
func TestCodexConnectionLinksOpenTheSharedAppPage(t *testing.T) {
	h := (&servicePanel{}).handler("moved-key")
	request := func(method, target string) *http.Request {
		r := httptest.NewRequest(method, target, strings.NewReader("{}"))
		r.Host = "127.0.0.1:1"
		return r
	}
	page := httptest.NewRecorder()
	h.ServeHTTP(page, request("GET", "/connections/codex?k=moved-key"))
	want := "/app/" + integrations.HelperOf("codex") + "?k=moved-key"
	if page.Code != http.StatusSeeOther || page.Header().Get("Location") != want {
		t.Fatalf("page: %d %q, want 303 %q", page.Code, page.Header().Get("Location"), want)
	}
	for _, method := range []string{"GET", "POST"} {
		call := httptest.NewRecorder()
		r := request(method, "/connections/codex/state")
		r.Header.Set("X-Panel-Key", "moved-key")
		h.ServeHTTP(call, r)
		if call.Code != http.StatusGone || strings.TrimSpace(call.Body.String()) != connectionPageMovedSentence {
			t.Fatalf("%s call: %d %q", method, call.Code, call.Body.String())
		}
	}
	unkeyed := httptest.NewRecorder()
	h.ServeHTTP(unkeyed, request("GET", "/connections/codex/state"))
	if unkeyed.Code != http.StatusForbidden {
		t.Fatalf("unkeyed call: %d", unkeyed.Code)
	}
}
