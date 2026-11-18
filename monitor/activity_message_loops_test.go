package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

type messageLoopPanelFake struct {
	messagePersonFake
	err   error
	calls int
}

func (f *messageLoopPanelFake) LoopsForPerson() (msg.LoopPage, error) {
	f.calls++
	return msg.LoopPage{Outcome: msg.OutcomeForbidden, Revision: "private", Pairs: []msg.LoopPair{{ID: "private"}}}, f.err
}

func (f *messageLoopPanelFake) SetLoopRepliesForPerson(msg.LoopRepliesEdit) (msg.LoopEditResult, error) {
	f.calls++
	return msg.LoopEditResult{Outcome: msg.OutcomePage}, f.err
}

func (f *messageLoopPanelFake) ContinueLoopForPerson(string, string) (msg.LoopEditResult, error) {
	f.calls++
	return msg.LoopEditResult{Outcome: msg.OutcomePage}, f.err
}

func TestMessageLoopPanelRequiresKeyHeaderAndClosedEdit(t *testing.T) {
	fake := &messageLoopPanelFake{}
	old := messagePersonOperator
	messagePersonOperator = func(context.Context) (messagePersonReader, error) { return fake, nil }
	t.Cleanup(func() { messagePersonOperator = old })
	panel := (&servicePanel{}).handler("test-key")
	const path = "/activity/messages/loops"
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		req := httptest.NewRequest(method, path+"?k=test-key", nil)
		req.Host = "127.0.0.1:8734"
		resp := httptest.NewRecorder()
		panel.ServeHTTP(resp, req)
		if resp.Code != http.StatusForbidden {
			t.Fatalf("%s accepted a query-string key: %d", method, resp.Code)
		}
	}
	for _, body := range []string{
		`{"action":"global","revision":"` + strings.Repeat("a", 64) + `","replies":7}`,
		`{"action":"global","revision":"` + strings.Repeat("a", 64) + `","replies":6} {}`,
		`{"action":"continue","conversation":"` + strings.Repeat("a", 64) + `","stop":"` + strings.Repeat("a", 48) + `","other":42}`,
	} {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Host = "127.0.0.1:8734"
		req.Header.Set("X-Panel-Key", "test-key")
		resp := httptest.NewRecorder()
		panel.ServeHTTP(resp, req)
		if resp.Code != http.StatusBadRequest {
			t.Fatalf("invalid edit returned %d", resp.Code)
		}
	}
	if fake.calls != 0 {
		t.Fatal("an invalid HTTP request reached the native operator")
	}
	response := panelRequest(t, panel, path, nil)
	page := decodePanel[activityMessageLoopPage](t, response.Code, response.Body.Bytes())
	if page.Outcome != "forbidden" || page.Revision != "" || len(page.Pairs) != 0 || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("forbidden page exposed private state: %+v", page)
	}
	fake.err = &msg.ServiceError{Code: msg.ServiceErrorCodeUnknownMethod}
	response = panelRequest(t, panel, path, nil)
	page = decodePanel[activityMessageLoopPage](t, response.Code, response.Body.Bytes())
	if page.Outcome != "unsupported" || page.Revision != "" || len(page.Pairs) != 0 {
		t.Fatalf("old runtime was not hidden: %+v", page)
	}
}
