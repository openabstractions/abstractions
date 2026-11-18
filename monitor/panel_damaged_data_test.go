package main

import (
	"bytes"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A page error is logged once with the page, the call and the cause; a failed
// Panel call logs the same facts from the route guard.
func TestPanelPageErrorsAreLogged(t *testing.T) {
	var buf bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(previous) })
	h := newTestPanel(t).handler("test-key")
	r := panelRequest(t, h, "/panel/page-error", map[string]string{"page": "/work", "call": "/activity", "cause": "record field missing: At"})
	if r.Code != http.StatusNoContent {
		t.Fatalf("page error report: %d %s", r.Code, r.Body.String())
	}
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	found := 0
	for _, line := range lines {
		if strings.Contains(line, "page=/work") && strings.Contains(line, "call=/activity") && strings.Contains(line, "cause=record field missing: At") {
			found++
		}
	}
	if found != 1 {
		t.Fatalf("page error log lines = %d: %s", found, buf.String())
	}
	buf.Reset()
	bad := panelRequest(t, h, "/downloads/rows", map[string]string{"operation": "", "action": "nope"})
	if bad.Code != http.StatusBadRequest {
		t.Fatalf("invalid download action: %d", bad.Code)
	}
	if got := strings.TrimSpace(buf.String()); !strings.Contains(got, "page=/downloads/rows") || !strings.Contains(got, "call=POST /downloads/rows") || !strings.Contains(got, "cause=") {
		t.Fatalf("failed Panel call log: %q", got)
	}
}

// The page error reporter is behind the Panel session key and refuses text
// that could start a log line or grow without end.
func TestPanelPageErrorNeedsSessionAndBoundedText(t *testing.T) {
	var buf bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(previous) })
	h := newTestPanel(t).handler("test-key")
	for name, body := range map[string]map[string]string{
		"newline":  {"page": "/work", "call": "/activity", "cause": "bad\n2026/12/20 injected line"},
		"carriage": {"page": "/work", "call": "/activity", "cause": "bad\rinjected"},
		"long":     {"page": "/work", "call": "/activity", "cause": strings.Repeat("x", 600)},
		"longpage": {"page": "/" + strings.Repeat("p", 300), "call": "/activity", "cause": "x"},
		"empty":    {"page": "", "call": "/activity", "cause": "x"},
	} {
		buf.Reset()
		r := panelRequest(t, h, "/panel/page-error", body)
		if r.Code != http.StatusBadRequest {
			t.Fatalf("%s: %d", name, r.Code)
		}
		if strings.Contains(buf.String(), "injected") || strings.Contains(buf.String(), "page=/work") {
			t.Fatalf("%s wrote the report: %q", name, buf.String())
		}
	}
	buf.Reset()
	req := httptest.NewRequest("POST", "/panel/page-error", strings.NewReader(`{"page":"/work","call":"/activity","cause":"x"}`))
	req.Host = "127.0.0.1:8734"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden || buf.Len() != 0 {
		t.Fatalf("missing session key: %d %q", rec.Code, buf.String())
	}
}
