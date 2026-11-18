package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
)

// The Codex and OpenCode connection pages lead to the shared app page of
// their integration, and a call of an older page still open answers 410
// with one plain sentence.
func TestConnectionLinksOpenTheSharedAppPage(t *testing.T) {
	for _, entry := range []string{"codex", "opencode"} {
		t.Run(entry, func(t *testing.T) { testConnectionLinkMoved(t, entry) })
	}
}

func testConnectionLinkMoved(t *testing.T, entry string) {
	h := (&servicePanel{}).handler("moved-key")
	request := func(method, target string) *http.Request {
		r := httptest.NewRequest(method, target, strings.NewReader("{}"))
		r.Host = "127.0.0.1:1"
		return r
	}
	page := httptest.NewRecorder()
	h.ServeHTTP(page, request("GET", "/connections/"+entry+"?k=moved-key"))
	want := "/app/" + integrations.HelperOf(entry) + "?k=moved-key"
	if page.Code != http.StatusSeeOther || page.Header().Get("Location") != want {
		t.Fatalf("page: %d %q, want 303 %q", page.Code, page.Header().Get("Location"), want)
	}
	for _, method := range []string{"GET", "POST"} {
		call := httptest.NewRecorder()
		r := request(method, "/connections/"+entry+"/state")
		r.Header.Set("X-Panel-Key", "moved-key")
		h.ServeHTTP(call, r)
		if call.Code != http.StatusGone || strings.TrimSpace(call.Body.String()) != connectionPageMovedSentence {
			t.Fatalf("%s call: %d %q", method, call.Code, call.Body.String())
		}
	}
	unkeyed := httptest.NewRecorder()
	h.ServeHTTP(unkeyed, request("GET", "/connections/"+entry+"/state"))
	if unkeyed.Code != http.StatusForbidden {
		t.Fatalf("unkeyed call: %d", unkeyed.Code)
	}
}
