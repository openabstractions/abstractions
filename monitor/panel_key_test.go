package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPanelAPIRequiresKeyHeader(t *testing.T) {
	const key = "fixture-key"
	handler := guard(key, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	for _, test := range []struct {
		header string
		want   int
	}{
		{"", http.StatusForbidden},
		{"incorrect", http.StatusForbidden},
		{key, http.StatusNoContent},
	} {
		request := httptest.NewRequest(http.MethodGet, "/setup/catalog?k="+key, nil)
		if test.header != "" {
			request.Header.Set("X-Panel-Key", test.header)
		}
		response := httptest.NewRecorder()
		handler(response, request)
		if response.Code != test.want {
			t.Fatalf("header %q: status %d, want %d", test.header, response.Code, test.want)
		}
	}
}

func TestPanelDocumentRoutesAdmitURLKeysOnlyForGET(t *testing.T) {
	const key = "fixture-key"
	panel := &servicePanel{setupApps: &applicationDirectoryFake{}}
	handler := panel.routes(key)
	request := func(method, path, query, header string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path+query, nil)
		if header != "" {
			r.Header.Set("X-Panel-Key", header)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	keyed := "?k=" + key
	documents := []string{
		"/", "/work", "/setup", "/downloads", "/logs", "/connections/claude",
		"/credentials-page", "/card", "/inference", "/machines", "/registry", "/storage", "/app/fixture",
	}
	for _, path := range documents {
		t.Run(path, func(t *testing.T) {
			if got := request(http.MethodGet, path, keyed, ""); got.Code != http.StatusOK ||
				!strings.HasPrefix(got.Header().Get("Content-Type"), "text/html") {
				t.Fatalf("GET document returned %d %q", got.Code, got.Header().Get("Content-Type"))
			}
			if got := request(http.MethodGet, path, "", ""); got.Code != http.StatusForbidden {
				t.Fatalf("GET without a key returned %d", got.Code)
			}
			for _, method := range []string{http.MethodHead, http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch, http.MethodOptions} {
				if got := request(method, path, keyed, ""); got.Code != http.StatusMethodNotAllowed ||
					got.Header().Get("Allow") != http.MethodGet ||
					strings.HasPrefix(got.Header().Get("Content-Type"), "text/html") {
					t.Errorf("%s document returned %d %q", method, got.Code, got.Header().Get("Content-Type"))
				}
			}
		})
	}
	if got := request(http.MethodPost, "/start", keyed, key); got.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST with the correct header reached the start document: %d", got.Code)
	}
	for alias, target := range navAliases {
		if got := request(http.MethodGet, alias, keyed, ""); got.Code != http.StatusFound || got.Header().Get("Location") != target+keyed {
			t.Errorf("GET alias %s returned %d %q", alias, got.Code, got.Header().Get("Location"))
		}
		if got := request(http.MethodPost, alias, keyed, ""); got.Code != http.StatusMethodNotAllowed || got.Header().Get("Location") != "" {
			t.Errorf("POST alias %s returned %d %q", alias, got.Code, got.Header().Get("Location"))
		}
	}
	if got := request(http.MethodGet, "/settings", keyed, ""); got.Code != http.StatusOK {
		t.Fatalf("GET on the shared Settings document returned %d", got.Code)
	}
	if got := request(http.MethodPost, "/settings", keyed, ""); got.Code != http.StatusNotFound {
		t.Fatalf("POST on the shared Settings document returned %d", got.Code)
	}
	if got := request(http.MethodGet, "/setup/catalog", keyed, ""); got.Code != http.StatusForbidden {
		t.Fatalf("GET on the Setup Catalog data route returned %d", got.Code)
	}
}
