package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// The Panel's key opens a page document from the address, and every call
// takes it from the X-Panel-Key header alone.
func TestPanelKeyInTheAddressOpensOnlyPageDocuments(t *testing.T) {
	handler := newTestPanel(t).handler("test-key")
	serve := func(target string, header bool) int {
		r := httptest.NewRequest(http.MethodGet, target, nil)
		r.Host = "127.0.0.1:8734"
		if header {
			r.Header.Set("X-Panel-Key", "test-key")
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w.Code
	}
	if code := serve("/?k=test-key", false); code == http.StatusForbidden {
		t.Errorf("the page document with its key in the address answered %d", code)
	}
	call := "/apps/registrations?source=providers&wait_ms=0"
	if code := serve(call+"&k=test-key", false); code != http.StatusForbidden {
		t.Errorf("a call with its key in the address and no header answered %d, want 403", code)
	}
	if code := serve(call, true); code == http.StatusForbidden {
		t.Errorf("a call with its key in the header answered %d", code)
	}
}
